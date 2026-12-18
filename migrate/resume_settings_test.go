package main

import (
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestResumeAutoSelectMigrationPostgres(t *testing.T) {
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

	exec := func(query string) {
		t.Helper()
		if err := tx.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE "user" (id_user bigint PRIMARY KEY)`)
	exec(`INSERT INTO "user" VALUES (1)`)
	if err := migrateResumeAutoSelect(tx); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	if err := tx.Raw(`SELECT resume_auto_select FROM "user" WHERE id_user = 1`).Scan(&enabled).Error; err != nil || enabled {
		t.Fatalf("existing user setting = %t, error = %v", enabled, err)
	}

	exec(`UPDATE "user" SET resume_auto_select = true WHERE id_user = 1`)
	if err := migrateResumeAutoSelect(tx); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO "user" (id_user) VALUES (2)`)
	var values []bool
	if err := tx.Raw(`SELECT resume_auto_select FROM "user" ORDER BY id_user`).Scan(&values).Error; err != nil {
		t.Fatal(err)
	}
	if len(values) != 2 || !values[0] || values[1] {
		t.Fatalf("settings after rerun = %v, want [true false]", values)
	}
}
