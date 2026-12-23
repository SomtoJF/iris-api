package jobsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/SomtoJF/iris-api/model"
	"github.com/SomtoJF/iris-api/temporal"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.temporal.io/sdk/client"
	"gorm.io/gorm"
)

type Endpoint struct {
	db             *gorm.DB
	temporalClient client.Client
	redis          *redis.Client
	logger         *slog.Logger
	taskQueueName  temporal.TaskQueueName
}

func NewEndpoint(db *gorm.DB, temporalClient client.Client, redis *redis.Client, logger *slog.Logger, taskQueueName temporal.TaskQueueName) *Endpoint {
	return &Endpoint{db: db, temporalClient: temporalClient, redis: redis, logger: logger, taskQueueName: taskQueueName}
}

const DAILY_SEARCH_LIMIT = 2
const jobSearchReuseWindow = 24 * time.Hour
const jobSearchHistoryTTL = 24 * time.Hour
const REDIS_JOB_SEARCH_KEY_PREFIX = "job_search:"

// JOB_SEARCH_HISTORY_MAX_ENTRIES caps Redis list length per user (newest-first via LPUSH).
const JOB_SEARCH_HISTORY_MAX_ENTRIES = 100

type JobDiscoveryWorkflowInput struct {
	TrackStatus bool   `json:"track_status,omitempty"`
	IdUser      uint   `json:"id_user"`
	RunID       string `json:"run_id,omitempty"`
	SearchQuery string `json:"search_query"`
	Location    string `json:"location"`
	DateCutoff  string `json:"date_cutoff"`
}

type JobDiscoveryWorkflowOutput struct {
	Status      model.JobSearchRunStatus
	SearchQuery string
	Location    string
	DateCutoff  *string
	RunID       string          `json:"run_id,omitempty"`
	Jobs        []DiscoveredJob `json:"jobs"`
}

type DiscoveredJob struct {
	LocationUnverified bool   `json:"location_unverified,omitempty"`
	Title              string `json:"title"`
	Url                string `json:"url"`
	CompanyName        string `json:"company_name"`
	CompanyDomain      string `json:"company_domain,omitempty"`
	// DatePosted is the date the job was posted in YYYY-MM-DD format
	DatePosted string `json:"date_posted"`
}

type RedisJobSearchPayload struct {
	IdUser       uint            `json:"id_user"`
	SearchQuery  string          `json:"search_query"`
	Location     string          `json:"location"`
	DateCutoff   string          `json:"date_cutoff"`
	Jobs         []DiscoveredJob `json:"jobs"`
	CurrentUsage int             `json:"current_usage"`
}

// triggerJobSearchJSON is the HTTP request body (camelCase JSON).
type triggerJobSearchRequest struct {
	SearchQuery string  `json:"searchQuery" binding:"required"`
	Location    string  `json:"location" binding:"required"`
	DateCutoff  *string `json:"dateCutoff"`
}

// jobSearchResponseJSON is the HTTP response for POST /jobs/search (camelCase JSON).
type jobSearchResponse struct {
	Status      model.JobSearchRunStatus `json:"status"`
	SearchQuery string                   `json:"searchQuery"`
	Location    string                   `json:"location"`
	DateCutoff  *string                  `json:"dateCutoff"`
	RunID       string                   `json:"runId,omitempty"`
	Jobs        []discoveredJobJSON      `json:"jobs"`
}

type discoveredJobJSON struct {
	LocationUnverified bool   `json:"locationUnverified,omitempty"`
	Title              string `json:"title"`
	Url                string `json:"url"`
	CompanyName        string `json:"companyName"`
	CompanyDomain      string `json:"companyDomain,omitempty"`
	DatePosted         string `json:"datePosted"`
	Applied            bool   `json:"applied"`
}

// JobSearchHistoryEntryJSON is one history row for API and Redis list v2 (camelCase JSON).
type JobSearchHistoryEntryJSON struct {
	SearchQuery string    `json:"searchQuery"`
	Location    string    `json:"location"`
	DateCutoff  string    `json:"dateCutoff"`
	RequestedAt time.Time `json:"requestedAt"`
}

func jobDiscoveryOutputToResponse(out JobDiscoveryWorkflowOutput, appliedUrls map[string]bool) jobSearchResponse {
	jobs := make([]discoveredJobJSON, 0, len(out.Jobs))
	for _, j := range out.Jobs {
		jobs = append(jobs, discoveredJobJSON{
			Title:              j.Title,
			Url:                j.Url,
			CompanyName:        j.CompanyName,
			CompanyDomain:      j.CompanyDomain,
			LocationUnverified: j.LocationUnverified,
			DatePosted:         j.DatePosted,
			Applied:            appliedUrls[j.Url],
		})
	}
	return jobSearchResponse{
		RunID: out.RunID, Status: out.Status, SearchQuery: out.SearchQuery,
		Location: out.Location, DateCutoff: out.DateCutoff, Jobs: jobs,
	}
}

func (e *Endpoint) getAppliedUrls(ctx context.Context, userId uint, urls []string) map[string]bool {
	if len(urls) == 0 {
		return nil
	}
	var appliedUrls []string
	if err := e.db.Model(&model.JobApplication{}).Where("id_user = ? AND url IN ? AND deleted_at IS NULL", userId, urls).Pluck("url", &appliedUrls).Error; err != nil {
		e.logger.ErrorContext(ctx, "failed to query applied urls", "error", err)
		return nil
	}
	m := make(map[string]bool, len(appliedUrls))
	for _, u := range appliedUrls {
		m[u] = true
	}
	return m
}

func extractUrls(jobs []DiscoveredJob) []string {
	urls := make([]string, 0, len(jobs))
	for _, j := range jobs {
		urls = append(urls, j.Url)
	}
	return urls
}

func (e *Endpoint) TriggerJobSearch(c *gin.Context) {
	userId := c.GetUint("userId")
	if userId == 0 {
		e.logger.InfoContext(c.Request.Context(), "unauthorized", "handler", "TriggerJobSearch")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var body triggerJobSearchRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		e.logger.WarnContext(c.Request.Context(), "failed to bind JSON", "handler", "TriggerJobSearch", "error", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	searchQuery := strings.TrimSpace(body.SearchQuery)
	location := strings.TrimSpace(body.Location)
	if searchQuery == "" || location == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Search query and location are required"})
		return
	}
	dateCutoff := ""
	if body.DateCutoff != nil {
		dateCutoff = strings.TrimSpace(*body.DateCutoff)
	}

	e.acceptJobSearch(c, userId, searchQuery, location, dateCutoff)
}

func (e *Endpoint) jobSearchResponse(ctx context.Context, userID uint, output JobDiscoveryWorkflowOutput) jobSearchResponse {
	return jobDiscoveryOutputToResponse(output, e.getAppliedUrls(ctx, userID, extractUrls(output.Jobs)))
}

func (e *Endpoint) GetJobSearchHistory(c *gin.Context) {
	userId := c.GetUint("userId")
	if userId == 0 {
		e.logger.InfoContext(c.Request.Context(), "unauthorized", "handler", "GetJobSearchHistory")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	entries := e.listJobSearchHistory(c.Request.Context(), userId)
	c.JSON(http.StatusOK, gin.H{"data": entries}) // []JobSearchHistoryEntryJSON
}

func jobSearchHistoryKey(userId uint) string {
	return fmt.Sprintf("%shistory:v2:%d", REDIS_JOB_SEARCH_KEY_PREFIX, userId)
}

// upsertJobSearchHistory records a successful search request (newest-first) while
// removing any existing matching entry (dedupe by searchQuery+location+dateCutoff).
// Fail-open: on any Redis/unmarshal errors it logs and returns without affecting request.
func (e *Endpoint) upsertJobSearchHistory(ctx context.Context, userId uint, searchQuery, location, dateCutoff string) {
	if e.redis == nil {
		return
	}
	entry := JobSearchHistoryEntryJSON{
		SearchQuery: searchQuery,
		Location:    location,
		DateCutoff:  dateCutoff,
		RequestedAt: time.Now().UTC(),
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		e.logger.ErrorContext(ctx, "job search history marshal failed", "error", err)
		return
	}
	key := jobSearchHistoryKey(userId)

	// Load existing list (newest-first) and drop duplicates by fingerprint.
	raw, err := e.redis.LRange(ctx, key, 0, -1).Result()
	if err != nil {
		e.logger.ErrorContext(ctx, "job search history redis LRANGE failed", "error", err)
		return
	}

	kept := make([]string, 0, len(raw))
	for i, s := range raw {
		var existing JobSearchHistoryEntryJSON
		if err := json.Unmarshal([]byte(s), &existing); err != nil {
			// If we can't parse an element, keep it to avoid destructive behavior.
			e.logger.ErrorContext(ctx, "job search history corrupt list element", "index", i, "error", err)
			kept = append(kept, s)
			continue
		}
		if existing.SearchQuery == searchQuery && existing.Location == location && existing.DateCutoff == dateCutoff {
			continue
		}
		kept = append(kept, s)
	}

	// Rebuild list with the new entry at the head.
	toWrite := make([]any, 0, 1+len(kept))
	toWrite = append(toWrite, string(payload))
	for _, s := range kept {
		toWrite = append(toWrite, s)
	}
	if len(toWrite) > JOB_SEARCH_HISTORY_MAX_ENTRIES {
		toWrite = toWrite[:JOB_SEARCH_HISTORY_MAX_ENTRIES]
	}

	pipe := e.redis.TxPipeline()
	pipe.Del(ctx, key)
	if len(toWrite) > 0 {
		pipe.RPush(ctx, key, toWrite...)
	}
	pipe.Expire(ctx, key, jobSearchHistoryTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		e.logger.ErrorContext(ctx, "job search history redis rebuild failed", "error", err)
		return
	}
}

// listJobSearchHistory returns history newest-first (Redis LPUSH order). On errors or corrupt elements, logs and fail-open (partial or empty slice).
func (e *Endpoint) listJobSearchHistory(ctx context.Context, userId uint) []JobSearchHistoryEntryJSON {
	out := make([]JobSearchHistoryEntryJSON, 0)
	if e.redis == nil {
		return out
	}
	key := jobSearchHistoryKey(userId)
	raw, err := e.redis.LRange(ctx, key, 0, -1).Result()
	if err != nil {
		e.logger.ErrorContext(ctx, "job search history redis LRANGE failed", "error", err)
		return out
	}
	out = make([]JobSearchHistoryEntryJSON, 0, len(raw))
	for i, s := range raw {
		var entry JobSearchHistoryEntryJSON
		if err := json.Unmarshal([]byte(s), &entry); err != nil {
			e.logger.ErrorContext(ctx, "job search history corrupt list element", "index", i, "error", err)
			continue
		}
		out = append(out, entry)
	}
	return out
}
