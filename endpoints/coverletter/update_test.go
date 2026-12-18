package coverletter

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestUpdateCoverLetter(t *testing.T) {
	dsn := os.Getenv("IRIS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set IRIS_TEST_POSTGRES_DSN to run the cover-letter integration test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	t.Cleanup(func() { tx.Rollback() })
	if err := tx.Exec(`CREATE TEMP TABLE cover_letter (
		id_cover_letter bigserial PRIMARY KEY,
		id_external uuid NOT NULL,
		id_user bigint NOT NULL,
		id_job_application bigint,
		status text NOT NULL,
		body text,
		workflow_id text,
		failure_reason text,
		updated_at timestamp,
		deleted_at timestamp
	) ON COMMIT DROP`).Error; err != nil {
		t.Fatal(err)
	}

	ready, attached, processing, failed, deleted := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if err := tx.Exec(`INSERT INTO cover_letter (id_external, id_user, id_job_application, status, body, deleted_at)
		VALUES (?, 1, NULL, 'ready', 'Original', NULL),
		       (?, 1, 5, 'ready', 'Original', NULL),
		       (?, 1, NULL, 'processing', 'Original', NULL),
		       (?, 1, NULL, 'failed', 'Original', NULL),
		       (?, 1, NULL, 'ready', 'Original', NOW())`, ready, attached, processing, failed, deleted).Error; err != nil {
		t.Fatal(err)
	}
	endpoint := &Endpoint{db: tx, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	router := gin.New()
	router.PUT("/coverletter/:id", func(c *gin.Context) {
		switch c.GetHeader("X-Test-User") {
		case "owner":
			c.Set("userId", uint(1))
		case "other":
			c.Set("userId", uint(2))
		}
		endpoint.UpdateCoverLetter(c)
	})
	cases := []struct {
		name, id, user, payload string
		status                  int
		body                    string
	}{
		{"replace", ready.String(), "owner", `{"coverLetter":" First\nSecond "}`, http.StatusNoContent, " First\nSecond "},
		{"clear", ready.String(), "owner", `{"coverLetter":""}`, http.StatusNoContent, ""},
		{"missing body", ready.String(), "owner", `{}`, http.StatusBadRequest, ""},
		{"null body", ready.String(), "owner", `{"coverLetter":null}`, http.StatusBadRequest, ""},
		{"invalid id", "invalid", "owner", `{"coverLetter":"Edited"}`, http.StatusBadRequest, ""},
		{"unauthenticated", ready.String(), "", `{"coverLetter":"Edited"}`, http.StatusUnauthorized, ""},
		{"different owner", ready.String(), "other", `{"coverLetter":"Edited"}`, http.StatusNotFound, ""},
		{"attached letter", attached.String(), "owner", `{"coverLetter":"Edited"}`, http.StatusNotFound, ""},
		{"deleted letter", deleted.String(), "owner", `{"coverLetter":"Edited"}`, http.StatusNotFound, ""},
		{"generation running", processing.String(), "owner", `{"coverLetter":"Edited"}`, http.StatusConflict, ""},
		{"generation failed", failed.String(), "owner", `{"coverLetter":"Edited"}`, http.StatusConflict, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/coverletter/"+tc.id, strings.NewReader(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Test-User", tc.user)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tc.status, rec.Body)
			}
			if rec.Code == http.StatusNoContent {
				var body string
				if err := tx.Raw("SELECT body FROM cover_letter WHERE id_external = ?", tc.id).Scan(&body).Error; err != nil {
					t.Fatal(err)
				}
				if body != tc.body {
					t.Fatalf("body = %q, want %q", body, tc.body)
				}
			}
		})
	}

	t.Run("AI edit locks the saved draft without clearing it", func(t *testing.T) {
		var body string
		const saved = "Latest draft for AI"
		if err := endpoint.replaceCoverLetterBody(t.Context(), ready, 1, saved); err != nil {
			t.Fatal(err)
		}
		stale := "Previous draft"
		if started, err := endpoint.beginCoverLetterRegeneration(t.Context(), ready, 1, "stale", &stale); err != nil || started {
			t.Fatalf("stale AI edit started = %v, error = %v", started, err)
		}
		if started, err := endpoint.beginCoverLetterRegeneration(t.Context(), ready, 1, "edit", nil); err != nil || !started {
			t.Fatalf("AI edit started = %v, error = %v", started, err)
		}
		if err := tx.Raw("SELECT body FROM cover_letter WHERE id_external = ?", ready).Scan(&body).Error; err != nil {
			t.Fatal(err)
		}
		if body != saved {
			t.Fatalf("saved draft during AI edit = %q, want %q", body, saved)
		}
		if started, err := endpoint.beginCoverLetterRegeneration(t.Context(), ready, 1, "duplicate", nil); err != nil || started {
			t.Fatalf("overlapping AI edit started = %v, error = %v", started, err)
		}
	})
}
