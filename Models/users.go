package Models

import(
	"gorm.io/gorm"
	"golang.org/x/crypto/bcrypt"
	
)

type User struct{
	gorm.Model
	Username   string `gorm:"unique;not null"`
	Email      string `gorm:"unique; not null"` 
	Sites      []Sites
	PasswordHash string `gorm:"unique"`
}

type SignupRequest struct {
	gorm.Model
	Username   string `json:"Username" binding:"required"`
	Email      string `json:"email" binding:"required,email"`
	Password   string `json:"password" binding:"required"`
  } 

type LoginRequest struct{
	gorm.Model
	Email string `json:"email" binding:"required"`
	Password string `json:"password" binding:"required"`
}


type AuthResponse struct {
	gorm.Model
	Token string
    Username string
	Email string
	Sites []Sites
} 

func (u *User) HashPassword(password string) error {
   bytes, err := bcrypt.GenerateFromPassword([]byte(password), 14)
   if err != nil{
	  return err
   }
   u.PasswordHash = string(bytes)
   return nil
}

func (u *User) CheckPassword(password string) error {
    return bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password))
}

