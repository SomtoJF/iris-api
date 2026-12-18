package coverletter

import (
	"context"
	"errors"
	"net/http"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type updateCoverLetterInput struct {
	CoverLetter *string `json:"coverLetter" binding:"required"`
}

var errCoverLetterNotReady = errors.New("cover letter is not ready to edit")

func (e *Endpoint) UpdateCoverLetter(c *gin.Context) {
	userID := c.GetUint("userId")
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid cover letter ID"})
		return
	}
	var input updateCoverLetterInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "coverLetter must be a string"})
		return
	}
	ctx := c.Request.Context()
	switch err := e.replaceCoverLetterBody(ctx, id, userID, *input.CoverLetter); {
	case err == nil:
		c.Status(http.StatusNoContent)
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "Cover letter not found"})
	case errors.Is(err, errCoverLetterNotReady):
		c.JSON(http.StatusConflict, gin.H{"error": "Cover letter is not ready to edit"})
	default:
		e.logger.ErrorContext(ctx, "failed to save cover letter", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save cover letter"})
	}
}

func (e *Endpoint) replaceCoverLetterBody(ctx context.Context, id uuid.UUID, userID uint, body string) error {
	result := e.standaloneCoverLetterQuery(id, userID).WithContext(ctx).
		Where("status = ?", model.CoverLetterStatusReady).Update("body", body)
	if result.Error != nil || result.RowsAffected != 0 {
		return result.Error
	}
	var letter model.CoverLetter
	if err := e.standaloneCoverLetterQuery(id, userID).WithContext(ctx).Select("id_cover_letter").First(&letter).Error; err != nil {
		return err
	}
	return errCoverLetterNotReady
}
