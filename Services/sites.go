package Services

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/syrillings/nora-backend/Models"
	"gorm.io/gorm"
)

const siteSyncEvery = 10 * time.Second

func WatchSites(ctx context.Context, ms *MonitorService) {
	migrated := false
	for {
		err := func() error {
			if !migrated {
				if err := migrate(db.WithContext(ctx)); err != nil {
					return fmt.Errorf("migrate: %w", err)
				}
				migrated = true
				log.Println("database connected")
			}
			qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var sites []Models.Sites
			if err := db.WithContext(qctx).Where("is_active = ?", true).Find(&sites).Error; err != nil {
				return err
			}
			ms.Sync(ctx, "site:", siteMonitors(sites))
			return nil
		}()
		if err != nil && ctx.Err() == nil {
			log.Printf("database unavailable, still watching what is already loaded: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(siteSyncEvery):
		}
	}
}

// Not AutoMigrate: on existing tables it runs a query pgx refuses on Nile,
// which reports its encoding as "UTF-8" where pgx insists on "UTF8".
func migrate(tx *gorm.DB) error {
	m := tx.Migrator()
	for _, model := range []any{&Models.User{}, &Models.Sites{}, &Models.SiteCheck{}} {
		if !m.HasTable(model) {
			if err := m.CreateTable(model); err != nil {
				return err
			}
			continue
		}
		stmt := &gorm.Statement{DB: tx}
		if err := stmt.Parse(model); err != nil {
			return err
		}
		for _, column := range stmt.Schema.DBNames {
			if !m.HasColumn(model, column) {
				if err := m.AddColumn(model, column); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func siteMonitors(sites []Models.Sites) []Monitor {
	var monitors []Monitor
	for _, s := range sites {
		m := Monitor{
			ID: fmt.Sprintf("site:%d", s.ID), SiteID: s.ID, Name: s.Name, URL: s.URL,
			Interval: Duration(time.Duration(max(s.CheckInterval, 5)) * time.Second),
		}
		if err := m.normalize(); err != nil {
			log.Printf("site %d cannot be watched: %v", s.ID, err)
			continue
		}
		monitors = append(monitors, m)
	}
	return monitors
}

// Only status changes get a SiteCheck row; storing every check would flood the table.
func RecordSiteResult(m Monitor, r Result, status Models.SiteStatus, changed bool) {
	if m.SiteID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx := db.WithContext(ctx)

	err := tx.Model(&Models.Sites{}).Where("id = ?", m.SiteID).
		Updates(map[string]any{"last_checked": time.Now(), "last_status": status}).Error
	if err == nil && changed {
		err = tx.Create(&Models.SiteCheck{
			SiteID: int(m.SiteID), SiteStatus: status, StatusCode: r.StatusCode,
			Latency: r.Latency.Milliseconds(), Error: r.Error,
		}).Error
	}
	if err != nil {
		log.Printf("could not record check for %s: %v", m.Name, err)
	}
}
