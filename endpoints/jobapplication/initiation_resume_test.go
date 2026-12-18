package jobapplication

import (
	"net/http/httptest"
	"os"
	"testing"

	"github.com/SomtoJF/iris-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestResolveInitiationResumePostgres(t *testing.T) {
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
		`CREATE TEMP TABLE resume (
			id_resume bigint PRIMARY KEY, id_user bigint, id_external uuid,
			is_active boolean, created_at timestamp, deleted_at timestamp
		)`,
		`INSERT INTO resume VALUES
			(1, 8, '00000000-0000-0000-0000-000000000001', true, now(), NULL),
			(2, 8, '00000000-0000-0000-0000-000000000002', false, now(), NULL),
			(3, 8, '00000000-0000-0000-0000-000000000003', false, now(), now()),
			(4, 9, '00000000-0000-0000-0000-000000000004', false, now(), NULL)`,
	} {
		if err := tx.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	chosen := "00000000-0000-0000-0000-000000000002"
	deleted := "00000000-0000-0000-0000-000000000003"
	other := "00000000-0000-0000-0000-000000000004"
	for _, tt := range []struct {
		user    uint
		pref    bool
		pick    *string
		id      uint
		auto    bool
		missing bool
	}{
		{8, false, nil, 1, false, false},
		{8, true, nil, 1, true, false},
		{8, true, &chosen, 2, false, false},
		{8, true, &deleted, 0, false, true},
		{8, true, &other, 0, false, true},
		{9, true, nil, 4, true, false},
		{9, false, nil, 0, false, true},
		{10, true, nil, 0, true, true},
	} {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/jobs/apply", nil)
		ctx.Set("currentUser", model.User{IdUser: tt.user, ResumeAutoSelect: tt.pref})
		resume, auto, err := ResolveInitiationResume(ctx, tx, tt.user, tt.pick)
		if resume.IdResume != tt.id || auto != tt.auto || (err != nil) != tt.missing {
			t.Errorf("user %d, pref %t, pick %v: got resume %d, auto %t, err %v", tt.user, tt.pref, tt.pick, resume.IdResume, auto, err)
		}
	}
}
