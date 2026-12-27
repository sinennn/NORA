package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	controllers "github.com/syrillings/nora-backend/Controllers"
	middleware "github.com/syrillings/nora-backend/MiddleWare"
	"github.com/syrillings/nora-backend/Services"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

const usage = `usage:
  nora              watch everything and send alerts
  nora check        check every monitor in the file once and print the results
  nora test-alert   send a test message to every recipient`

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf(".env: %w", err)
	}
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	switch command {
	case "":
		return watch()
	case "check":
		return checkOnce()
	case "test-alert":
		return testAlert()
	default:
		return errors.New(usage)
	}
}

func loadMonitors() ([]Services.Monitor, error) {
	return Services.LoadMonitors(env("MONITORS_FILE", "monitors.json"))
}

func loadNotifier() (*Services.Notifier, error) {
	channels, err := Services.ChannelsFromEnv()
	if err != nil {
		return nil, err
	}
	if len(channels) == 0 {
		return nil, errors.New("nobody to alert: set ALERT_TELEGRAM, ALERT_DISCORD, ALERT_EMAILS or ALERT_WHATSAPP (see .env.example)")
	}
	return Services.NewNotifier(channels), nil
}

func checkOnce() error {
	monitors, err := loadMonitors()
	if err != nil {
		return err
	}
	results := make([]Services.Result, len(monitors))
	var wg sync.WaitGroup
	for i, m := range monitors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = Services.Check(context.Background(), m)
		}()
	}
	wg.Wait()
	failed := 0
	for i, r := range results {
		word := "UP  "
		if !r.OK {
			word = "DOWN"
			failed++
		}
		fmt.Printf("%s  %6dms  HTTP %-3d  %s  %s\n", word, r.Latency.Milliseconds(), r.StatusCode, monitors[i].Name, r.Error)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d are down", failed, len(monitors))
	}
	return nil
}

func testAlert() error {
	notifier, err := loadNotifier()
	if err != nil {
		return err
	}
	if err := notifier.SendNow(Services.Alert{Kind: Services.AlertTest, At: time.Now()}); err != nil {
		return err
	}
	for _, ch := range notifier.Channels {
		fmt.Println("accepted:", ch.Name())
	}
	fmt.Println("Now check that each one actually arrived.")
	return nil
}

func watch() error {
	monitors, err := loadMonitors()
	if err != nil {
		return err
	}
	notifier, err := loadNotifier()
	if err != nil {
		return err
	}
	remind, err := time.ParseDuration(env("REMIND_EVERY", "30m"))
	if err != nil {
		return fmt.Errorf("REMIND_EVERY: %w", err)
	}
	dsn := os.Getenv("DIRECT_URL")
	if len(monitors) == 0 && dsn == "" {
		return errors.New("nothing to watch: add monitors.json, or set DIRECT_URL to use sites from the database")
	}
	for _, ch := range notifier.Channels {
		log.Printf("alerting %s", ch.Name())
	}
	if len(notifier.Channels) == 1 {
		log.Println("WARNING: only one recipient, so if that service fails you hear nothing")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ms := Services.NewMonitorService(notifier, env("STATE_FILE", "nora-state.json"), remind)
	router := gin.New()
	router.Use(gin.Recovery())
	router.GET("/ping", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"message": "pong"}) })

	if dsn != "" {
		secret := os.Getenv("JWT_SECRET")
		if secret == "" {
			return errors.New("DIRECT_URL is set, so JWT_SECRET is required too: without it anyone could forge a login")
		}
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
			// NORA must start even when its database is down.
			DisableAutomaticPing: true,
			// Nile has a built-in "users" table.
			NamingStrategy: schema.NamingStrategy{TablePrefix: "nora_"},
		})
		if err != nil {
			return fmt.Errorf("DIRECT_URL: %w", err)
		}
		Services.InitDB(db)
		setupRoutes(router, db, []byte(secret))
		ms.OnResult = Services.RecordSiteResult
		go Services.WatchSites(ctx, ms)
	}

	ms.Sync(ctx, "file:", monitors)
	if url := os.Getenv("HEARTBEAT_URL"); url != "" {
		go heartbeat(ctx, url)
	} else {
		log.Println("WARNING: HEARTBEAT_URL is not set, so nobody will tell you if NORA itself dies")
	}

	server := &http.Server{Addr: ":" + env("PORT", "5000"), Handler: router, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("API not available, still watching: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("stopping")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	notifier.Wait(8 * time.Second)
	return nil
}

func heartbeat(ctx context.Context, url string) {
	client := &http.Client{Timeout: 10 * time.Second}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		resp, err := client.Get(url)
		if err != nil {
			log.Printf("heartbeat failed: %v", err)
		} else {
			resp.Body.Close()
			if resp.StatusCode >= 400 {
				log.Printf("heartbeat failed: HTTP %d", resp.StatusCode)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func setupRoutes(server *gin.Engine, db *gorm.DB, jwtSecret []byte) {
	siteController := controllers.NewSiteController(db)
	// Every site alerts the operator, so strangers must not be able to add any.
	if os.Getenv("ALLOW_SIGNUP") == "true" {
		server.POST("/signup", Services.Signup)
	}
	server.POST("/login", Services.Login)

	protected := server.Group("/api").Use(middleware.AuthMiddleware(jwtSecret))
	protected.GET("/sites", siteController.GetSites)
	protected.POST("/sites", siteController.AddSite)
	protected.DELETE("/sites/:id", siteController.DeleteSite)
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
