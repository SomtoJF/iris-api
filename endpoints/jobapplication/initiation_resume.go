package jobapplication

import (
	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ResolveInitiationResume returns the resume to use while initiation runs and
// whether the workflow should choose a better match after extracting the job.
func ResolveInitiationResume(c *gin.Context, db *gorm.DB, userID uint, externalID *string) (model.Resume, bool, error) {
	query := db.WithContext(c.Request.Context()).Where("id_user = ? AND deleted_at IS NULL", userID)
	var resume model.Resume
	if externalID != nil && *externalID != "" {
		err := query.Where("id_external = ?", *externalID).First(&resume).Error
		return resume, false, err
	}

	user, _ := c.Value("currentUser").(model.User)
	if user.ResumeAutoSelect {
		err := query.Order("is_active DESC NULLS LAST, created_at DESC, id_resume DESC").First(&resume).Error
		return resume, true, err
	}

	err := query.Where("is_active = true").First(&resume).Error
	return resume, false, err
}
