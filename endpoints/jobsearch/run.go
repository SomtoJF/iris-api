package jobsearch

import (
	"context"
	"errors"
	"net/http"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func (e *Endpoint) GetLatestJobSearchRun(c *gin.Context) {
	userID := c.GetUint("userId")
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	run, err := latestRun(e.db.WithContext(c.Request.Context()), userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusOK, nil)
		return
	}
	if err != nil {
		e.respondRunError(c, err)
		return
	}
	e.respondRun(c, userID, run.IdExternal)
}

func (e *Endpoint) GetJobSearchRun(c *gin.Context) {
	userID := c.GetUint("userId")
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := uuid.Parse(c.Param("runId"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Search run not found"})
		return
	}
	e.respondRun(c, userID, id)
}

func (e *Endpoint) respondRun(c *gin.Context, userID uint, id uuid.UUID) {
	ctx := c.Request.Context()
	output, err := e.loadJobSearchRun(ctx, userID, id)
	if err != nil {
		e.respondRunError(c, err)
		return
	}
	c.JSON(http.StatusOK, e.jobSearchResponse(ctx, userID, output))
}

func (e *Endpoint) respondRunError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Search run not found"})
		return
	}
	e.logger.ErrorContext(c.Request.Context(), "load job search run", "error", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load search run"})
}

func latestRun(db *gorm.DB, userID uint) (model.JobSearchRun, error) {
	var run model.JobSearchRun
	active := db.Where("id_user = ? AND status = ?", userID, model.JobSearchRunStatusProcessing).Take(&run).Error
	if !errors.Is(active, gorm.ErrRecordNotFound) {
		return run, active
	}
	err := db.Where("id_user = ?", userID).Order("id_job_search_run DESC").Take(&run).Error
	return run, err
}

func (e *Endpoint) loadJobSearchRun(ctx context.Context, userID uint, id uuid.UUID) (JobDiscoveryWorkflowOutput, error) {
	db := e.db.WithContext(ctx)
	var run model.JobSearchRun
	if err := db.Where("id_external = ? AND id_user = ?", id, userID).Take(&run).Error; err != nil {
		return JobDiscoveryWorkflowOutput{}, err
	}
	if run.Status == model.JobSearchRunStatusProcessing {
		e.reconcileJobSearch(ctx, run)
	}
	return readJobSearchOutput(db, run.IdJobSearchRun)
}

func readJobSearchOutput(db *gorm.DB, id uint) (JobDiscoveryWorkflowOutput, error) {
	var run model.JobSearchRun
	err := db.Preload("Results", func(db *gorm.DB) *gorm.DB { return db.Order("id_job_search_result") }).
		Preload("Results.Company", "deleted_at IS NULL").Take(&run, id).Error
	if err != nil {
		return JobDiscoveryWorkflowOutput{}, err
	}
	output := outputForRun(run)
	if run.Status != model.JobSearchRunStatusCompleted {
		return output, nil
	}
	for _, result := range run.Results {
		job := DiscoveredJob{Title: result.Title, Url: result.URL, CompanyName: result.CompanyName, LocationUnverified: result.LocationUnverified}
		if result.DatePosted != nil {
			job.DatePosted = result.DatePosted.Format("2006-01-02")
		}
		if result.Company != nil {
			job.CompanyDomain = result.Company.Domain
		}
		output.Jobs = append(output.Jobs, job)
	}
	return output, nil
}

func outputForRun(run model.JobSearchRun) JobDiscoveryWorkflowOutput {
	return JobDiscoveryWorkflowOutput{
		RunID: run.IdExternal.String(), Status: run.Status, SearchQuery: run.SearchText,
		Location: run.Location, DateCutoff: run.DateCutoff, Jobs: []DiscoveredJob{},
	}
}
