package auth

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestResumeSettingsPostgres(t *testing.T) {
	dsn := os.Getenv("IRIS_RESUME_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("IRIS_RESUME_TEST_DATABASE_URL is unset")
	}
	db, err := gorm.Open(postgres.Open(dsn))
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
	t.Cleanup(func() { _ = tx.Rollback().Error })
	for _, stmt := range []string{
		`CREATE TEMP TABLE "user" (
			id_user bigint PRIMARY KEY, resume_auto_select boolean NOT NULL DEFAULT false,
			updated_at timestamp, deleted_at timestamp
		)`,
		`INSERT INTO "user" (id_user) VALUES (1), (2)`,
	} {
		if err := tx.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}

	endpoint := NewEndpoint(tx, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tt := range []struct {
		body string
		user uint
		code int
		want bool
	}{
		{`{"resumeAutoSelect":true}`, 0, http.StatusUnauthorized, false},
		{`{}`, 1, http.StatusBadRequest, false},
		{`{"resumeAutoSelect":null}`, 1, http.StatusBadRequest, false},
		{`{"resumeAutoSelect":"false"}`, 1, http.StatusBadRequest, false},
		{`{"resumeAutoSelect":true}`, 1, http.StatusOK, true},
		{`{"resumeAutoSelect":false}`, 1, http.StatusOK, false},
	} {
		response := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(response)
		ctx.Set("userId", tt.user)
		ctx.Request = httptest.NewRequest(http.MethodPatch, "/me/resume-settings", strings.NewReader(tt.body))
		ctx.Request.Header.Set("Content-Type", "application/json")
		endpoint.UpdateResumeSettings(ctx)
		if response.Code != tt.code {
			t.Fatalf("PATCH %s: status %d, want %d (%s)", tt.body, response.Code, tt.code, response.Body)
		}
		var values []bool
		if err := tx.Raw(`SELECT resume_auto_select FROM "user" ORDER BY id_user`).Scan(&values).Error; err != nil {
			t.Fatal(err)
		}
		if len(values) != 2 || values[0] != tt.want || values[1] {
			t.Fatalf("PATCH %s: settings = %v, want [%t false]", tt.body, values, tt.want)
		}
	}
}
