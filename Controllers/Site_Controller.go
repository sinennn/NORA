package controllers

import (
	"net/http"
	"github.com/gin-gonic/gin"
	"github.com/syrillings/nora-backend/Models"
	"github.com/syrillings/nora-backend/Services"
	"gorm.io/gorm"
)


type SiteController struct{
	db*gorm.DB
}

func NewSiteController(db*gorm.DB) *SiteController{
		return &SiteController{db:db}
}

func (sc*SiteController) AddSite (c*gin.Context){
	var input struct{
		Name string `json:"name"`
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&input); err != nil{
		c.JSON(http.StatusBadRequest, gin.H{"error":err.Error()})
		return
	}

	userID := c.GetUint("userID")
	if userID == 0{
	   c.JSON(http.StatusUnauthorized, gin.H{"err":"User not authenticated"})
	   return
	} 

	siteURL, err := Services.NormalizeURL(input.URL)
	if err != nil || input.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name and a valid http or https url are required"})
		return
	}

	newSite:= Models.Sites{
		URL : siteURL,
		Name : input.Name,
		UserID: uint(userID),
	}

    if err := sc.db.Create(&newSite). Error; err != nil{
      c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create new site"})
	  return
	}
     
      c.JSON(http.StatusCreated, newSite)

}

       
 func (sc*SiteController) GetSites (c*gin.Context){
	
	userID := c.GetUint("userID")
	if userID == 0{
	   c.JSON(http.StatusUnauthorized, gin.H{"err":"User not authenticated"})
	   return
	} 

	var Sites []Models.Sites
	if err := sc.db.Where("user_id = ?", userID).Find(&Sites).Error; err != nil{
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch user's sites"});
		c.Abort()
		return
	}

      c.JSON(http.StatusOK, Sites)

  }

  func (sc *SiteController) DeleteSite(c*gin.Context){
       
      siteID := c.Param("id")
	  userID := c.GetUint("userID")

	  result := sc.db.Where("id = ? AND user_id = ?", siteID, userID).Delete(&Models.Sites{})
      if result.Error != nil{
		c.JSON(http.StatusInternalServerError, gin.H{"error":"Failed to delete site"})
	    c.Abort()
		return
	}

	if result.RowsAffected == 0{
		c.JSON(http.StatusNotFound, gin.H{"error":"Site not found"})
		return
	}

      c.String(http.StatusNoContent, "No Content")
}

