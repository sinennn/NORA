package Services

import (
	"net/http"
	"os"
	"time"
   	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/syrillings/nora-backend/Models"
	"gorm.io/gorm"
)

var (
	db        *gorm.DB 
	jwtSecret string
)

func InitDB(database *gorm.DB) {
	db = database
	db.AutoMigrate(&Models.User{})
	db.AutoMigrate(&Models.Sites{})
}

func generateToken(userID uint, email string) (string, error) {

	jwtSecret = os.Getenv("JWT_SECRET")
	claims := jwt.MapClaims{
		"user_id": userID,
		"email":   email,
		"exp":     time.Now().Add(time.Hour * 24).Unix(), 
		"created_at":     time.Now().Unix(),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)

	tokenString, err := token.SignedString([]byte(jwtSecret))
	if err != nil {
		return "", err
	}
	return tokenString, nil
}


func Signup(c *gin.Context) {
	var req Models.SignupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	
	var user Models.User
	if db.Where("email = ?", req.Email).First(&user).Error == nil {
	c.JSON(401, gin.H{"error": "Oops! Email is already in use"})
		return
	}

	newUser := Models.User{
		Username: req.Username,
		Email:    req.Email,
	}

	if err := newUser.HashPassword(req.Password); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error creating user"})
		return
	}

	if err := db.Create(&newUser).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error saving user"})
	}

	token, err := generateToken(newUser.ID, user.Email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error generating token"})
		return
	}

	c.JSON(http.StatusCreated, Models.AuthResponse{
		Token:    token,
		Username: newUser.Username,
		Email:    newUser.Email,
	})

}

func Login(c *gin.Context) {
	var req Models.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(401, gin.H{"error": "Invalid Credentials"})
		return
	}

	var user Models.User
	if err := db.Where("email=?", req.Email).First(&user).Error; err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid Login Credetials"})
		return
	}

	if err := user.CheckPassword(req.Password); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Password or email is incorrect"})
		return
	}

	token, err := generateToken(user.ID, user.Email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Error generating token"})
		return
	}

	c.JSON(http.StatusOK, Models.AuthResponse{
		Username: user.Username,
		Token:    token,
		Email:    user.Email,
		Sites:    user.Sites,
	})

}
