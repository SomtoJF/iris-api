package jobsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	jobSearchExecutionTimeout = 40 * time.Minute
	jobSearchStartGrace       = 15 * time.Second
)

func (e *Endpoint) acceptJobSearch(c *gin.Context, userID uint, query, location, dateCutoff string) {
	ctx := c.Request.Context()
	run, created, err := e.reserveAfterReconcile(ctx, userID, query, location, dateCutoff)
	if err != nil {
		e.respondRunError(c, err)
		return
	}
	if !created {
		if run.Status == model.JobSearchRunStatusProcessing {
			c.JSON(http.StatusConflict, gin.H{
				"error": "A job search is already in progress",
				"runId": run.IdExternal.String(),
			})
			return
		}
		e.upsertJobSearchHistory(ctx, userID, query, location, dateCutoff)
		e.respondRun(c, userID, run.IdExternal)
		return
	}

	// The accepted search survives the HTTP client leaving the page.
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	e.dispatchJobSearch(startCtx, run)
	e.publishJobSearchRun(startCtx, run)
	e.upsertJobSearchHistory(startCtx, userID, query, location, dateCutoff)
	c.JSON(http.StatusAccepted, e.jobSearchResponse(ctx, userID, outputForRun(run)))
}

func (e *Endpoint) reserveAfterReconcile(ctx context.Context, userID uint, query, location, cutoff string) (model.JobSearchRun, bool, error) {
	run, created, err := e.reserveJobSearch(ctx, userID, query, location, cutoff)
	if err != nil || created || run.Status != model.JobSearchRunStatusProcessing || time.Since(run.CreatedAt) < jobSearchStartGrace {
		return run, created, err
	}
	e.reconcileJobSearch(ctx, run)
	return e.reserveJobSearch(ctx, userID, query, location, cutoff)
}

func (e *Endpoint) reserveJobSearch(ctx context.Context, userID uint, query, location, cutoff string) (model.JobSearchRun, bool, error) {
	var selected model.JobSearchRun
	var created bool
	err := e.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var user model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id_user").Take(&user, userID).Error; err != nil {
			return err
		}
		run, err := latestRun(tx, userID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && (run.Status == model.JobSearchRunStatusProcessing || reusableJobSearch(run, query, location, cutoff)) {
			selected = run
			return nil
		}
		selected = model.JobSearchRun{
			IdExternal: uuid.New(), UserID: userID, Status: model.JobSearchRunStatusProcessing,
			SearchText: query, Location: location,
		}
		if cutoff != "" {
			selected.DateCutoff = &cutoff
		}
		created = true
		return tx.Create(&selected).Error
	})
	return selected, created, err
}

func reusableJobSearch(run model.JobSearchRun, query, location, cutoff string) bool {
	return run.Status == model.JobSearchRunStatusCompleted && run.SearchText == query && run.Location == location &&
		cutoffText(run.DateCutoff) == cutoff && time.Since(run.CreatedAt) < jobSearchReuseWindow
}

func cutoffText(cutoff *string) string {
	if cutoff == nil {
		return ""
	}
	return *cutoff
}

func jobSearchWorkflowID(run model.JobSearchRun) string {
	return fmt.Sprintf("job-discovery-%d-%s", run.UserID, run.IdExternal)
}

func (e *Endpoint) dispatchJobSearch(ctx context.Context, run model.JobSearchRun) {
	options := client.StartWorkflowOptions{
		ID: jobSearchWorkflowID(run), TaskQueue: string(e.taskQueueName),
		WorkflowExecutionTimeout: jobSearchExecutionTimeout, WorkflowTaskTimeout: time.Minute,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}
	_, err := e.temporalClient.ExecuteWorkflow(ctx, options, "JobDiscoveryWorkflow", JobDiscoveryWorkflowInput{
		TrackStatus: true, RunID: run.IdExternal.String(), IdUser: run.UserID,
		SearchQuery: run.SearchText, Location: run.Location, DateCutoff: cutoffText(run.DateCutoff),
	})
	var duplicate *serviceerror.WorkflowExecutionAlreadyStarted
	if err == nil || errors.As(err, &duplicate) {
		return
	}
	e.logger.WarnContext(ctx, "start job search", "run_id", run.IdExternal, "error", err)
	var invalid *serviceerror.InvalidArgument
	var denied *serviceerror.PermissionDenied
	var namespace *serviceerror.NamespaceNotFound
	if errors.As(err, &invalid) || errors.As(err, &denied) || errors.As(err, &namespace) {
		e.failJobSearch(ctx, run)
	}
}

func (e *Endpoint) reconcileJobSearch(ctx context.Context, run model.JobSearchRun) {
	if e.temporalClient == nil || time.Since(run.CreatedAt) < jobSearchStartGrace {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	desc, err := e.temporalClient.DescribeWorkflowExecution(checkCtx, jobSearchWorkflowID(run), "")
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		if time.Since(run.CreatedAt) >= jobSearchExecutionTimeout {
			e.failJobSearch(ctx, run)
		} else {
			startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
			defer cancel()
			e.dispatchJobSearch(startCtx, run)
		}
		return
	}
	if err == nil {
		switch desc.GetWorkflowExecutionInfo().GetStatus() {
		case enumspb.WORKFLOW_EXECUTION_STATUS_FAILED, enumspb.WORKFLOW_EXECUTION_STATUS_CANCELED,
			enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED, enumspb.WORKFLOW_EXECUTION_STATUS_TIMED_OUT,
			enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED:
			e.failJobSearch(ctx, run)
		}
	}
}

func (e *Endpoint) failJobSearch(ctx context.Context, run model.JobSearchRun) {
	update := e.db.WithContext(ctx).Model(&model.JobSearchRun{}).
		Where("id_job_search_run = ? AND status = ?", run.IdJobSearchRun, model.JobSearchRunStatusProcessing).
		Update("status", model.JobSearchRunStatusFailed)
	if update.Error != nil {
		e.logger.ErrorContext(ctx, "mark job search failed", "error", update.Error)
		return
	}
	if update.RowsAffected != 0 {
		e.publishJobSearchRun(ctx, run)
	}
}

func (e *Endpoint) publishJobSearchRun(ctx context.Context, run model.JobSearchRun) {
	if e.redis == nil {
		return
	}
	message, err := json.Marshal(map[string]any{
		"action": "JOB_SEARCH_RUN_UPDATED",
		"data":   map[string]string{"runId": run.IdExternal.String()},
	})
	if err == nil {
		if err := e.redis.Publish(ctx, fmt.Sprintf("user:%d:events", run.UserID), message).Err(); err != nil {
			e.logger.WarnContext(ctx, "publish job search update", "error", err)
		}
	}
}
