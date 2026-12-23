package jobsearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestLoadJobSearchRunIsOwnerScoped(t *testing.T) {
	dsn := os.Getenv("IRIS_JOB_SEARCH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("IRIS_JOB_SEARCH_TEST_DATABASE_URL is unset")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db = db.Begin()
	if db.Error != nil {
		t.Fatal(db.Error)
	}
	defer db.Rollback()
	var ownerID, otherID, runID uint
	for _, id := range []*uint{&ownerID, &otherID} {
		if err := db.Raw(`INSERT INTO "user" DEFAULT VALUES RETURNING id_user`).Scan(id).Error; err != nil {
			t.Fatal(err)
		}
	}
	externalID := uuid.New()
	if err := db.Raw(`INSERT INTO job_search_run (id_external, id_user, search_text, location)
		VALUES (?, ?, 'engineer', 'NG') RETURNING id_job_search_run`, externalID, ownerID).Scan(&runID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`INSERT INTO job_search_result (id_job_search_run, url, title, company_name, indexed_snippet, location_unverified)
		VALUES (?, 'https://example.test/job', 'Engineer', 'Acme', 'Remote', true)`, runID).Error; err != nil {
		t.Fatal(err)
	}
	e := Endpoint{db: db}
	ctx := context.Background()
	if _, err := e.loadJobSearchRun(ctx, otherID, externalID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unexpected error for a search belonging to another user: %v", err)
	}
	output, err := e.loadJobSearchRun(ctx, ownerID, externalID)
	if err != nil || output.RunID != externalID.String() || len(output.Jobs) != 1 || !output.Jobs[0].LocationUnverified {
		t.Fatalf("load returned %+v, error %v", output, err)
	}
}

func TestOnlyOneProcessingSearchPerUser(t *testing.T) {
	dsn := os.Getenv("IRIS_JOB_SEARCH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("IRIS_JOB_SEARCH_TEST_DATABASE_URL is unset")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var userID uint
	if err := db.Raw(`INSERT INTO "user" DEFAULT VALUES RETURNING id_user`).Scan(&userID).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec(`DELETE FROM "user" WHERE id_user = ?`, userID) })

	e := Endpoint{db: db}
	type reservation struct {
		run     model.JobSearchRun
		created bool
		err     error
	}
	results := make(chan reservation, 2)
	for _, query := range []string{"engineer", "designer"} {
		go func() {
			run, created, err := e.reserveJobSearch(context.Background(), userID, query, "NG", "")
			results <- reservation{run: run, created: created, err: err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.created == second.created ||
		first.run.IdExternal != second.run.IdExternal || first.run.Status != model.JobSearchRunStatusProcessing {
		t.Fatalf("unexpected concurrent reservations: %+v, %+v", first, second)
	}

	t.Run("POST returns a conflict for the active run", func(t *testing.T) {
		router := gin.New()
		router.POST("/jobs/search", func(c *gin.Context) {
			c.Set("userId", userID)
			e.TriggerJobSearch(c)
		})
		for _, query := range []string{first.run.SearchText, "different search"} {
			body, err := json.Marshal(triggerJobSearchRequest{SearchQuery: query, Location: "NG"})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/jobs/search", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(response, request)

			var conflict struct {
				Error string `json:"error"`
				RunID string `json:"runId"`
			}
			err = json.Unmarshal(response.Body.Bytes(), &conflict)
			if response.Code != http.StatusConflict || err != nil || conflict.Error == "" || conflict.RunID != first.run.IdExternal.String() {
				t.Fatalf("POST returned %d %s, expected conflict for %s", response.Code, response.Body, first.run.IdExternal)
			}
		}
		var count int64
		if err := db.Model(&model.JobSearchRun{}).Where("id_user = ?", userID).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("expected one run after rejected requests, got %d, error %v", count, err)
		}
	})

	run, err := e.loadJobSearchRun(context.Background(), userID, first.run.IdExternal)
	if err != nil || run.Status != model.JobSearchRunStatusProcessing || run.SearchQuery == "" || run.Location != "NG" {
		t.Fatalf("resume processing search: %+v, %v", run, err)
	}
	if err := db.Model(&model.JobSearchRun{}).Where("id_external = ?", first.run.IdExternal).
		Update("status", model.JobSearchRunStatusFailed).Error; err != nil {
		t.Fatal(err)
	}
	next, created, err := e.reserveJobSearch(context.Background(), userID, "designer", "NG", "")
	if err != nil || !created || next.IdExternal == first.run.IdExternal {
		t.Fatalf("failed run blocked new search: %+v, %t, %v", next, created, err)
	}
}
