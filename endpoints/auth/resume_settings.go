package auth

import (
	"net/http"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
)

type resumeSettings struct {
	ResumeAutoSelect *bool `json:"resumeAutoSelect" binding:"required"`
}

func (e *Endpoint) UpdateResumeSettings(c *gin.Context) {
	userID := c.GetUint("userId")
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var settings resumeSettings
	if err := c.ShouldBindJSON(&settings); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "resumeAutoSelect must be a boolean"})
		return
	}

	result := e.DB.WithContext(c.Request.Context()).Model(&model.User{}).
		Where("id_user = ? AND deleted_at IS NULL", userID).
		Update("resume_auto_select", *settings.ResumeAutoSelect)
	if result.Error != nil {
		e.logger.ErrorContext(c.Request.Context(), "failed to update resume settings", "error", result.Error)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update resume settings"})
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": settings})
}
