package main

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/SomtoJF/iris-api/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestMigrateChatsPostgres(t *testing.T) {
	dsn := os.Getenv("CHAT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("CHAT_TEST_DATABASE_URL is unset")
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

	// Keep fixture tables isolated and route all queries through the same session.
	sqlDB.SetMaxOpenConns(1)
	schema := fmt.Sprintf("iris_chat_test_%d", time.Now().UnixNano())
	exec := func(query string) {
		t.Helper()
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	t.Cleanup(func() { exec("DROP SCHEMA " + schema + " CASCADE") })
	exec("SET search_path TO " + schema)
	exec(`CREATE TABLE "user" (id_user bigint PRIMARY KEY)`)
	exec(`CREATE TABLE job_application (
		id_job_application bigint PRIMARY KEY, id_user bigint NOT NULL REFERENCES "user"(id_user)
	)`)
	exec(`INSERT INTO "user" (id_user) VALUES (1),(2)`)
	exec(`INSERT INTO job_application VALUES (11,1),(22,2)`)

	for i := 0; i < 2; i++ {
		if err := migrateChats(db); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
	}
	if !db.Migrator().HasIndex(&model.ChatMessage{}, "idx_chat_message_text_search") {
		t.Fatal("message text index missing")
	}

	createChat := func(user uint, application *uint, code string) model.Chat {
		t.Helper()
		chat := model.Chat{UserId: user, JobApplicationId: application}
		checkSQLState(t, db.Create(&chat).Error, code)
		return chat
	}
	first := createChat(1, nil, "")
	if first.IdExternal == uuid.Nil || first.CreatedAt.IsZero() {
		t.Fatalf("missing chat defaults: %+v", first)
	}
	createChat(1, nil, "23505")
	own, other := uint(11), uint(22)
	checkSQLState(t, db.Model(&first).Update("id_job_application", other).Error, "23503")
	checkSQLState(t, db.Model(&first).Update("id_job_application", own).Error, "")
	createChat(1, &own, "23505")
	second := createChat(1, nil, "")
	createChat(3, nil, "23503")

	messages := []model.ChatMessage{
		{ChatId: first.IdChat, MessageText: "She interviews candidates.", IsUser: true},
		{ChatId: first.IdChat, MessageText: "The job is remote."},
		{ChatId: second.IdChat, MessageText: "An interview is scheduled."},
		{ChatId: first.IdChat, MessageText: "Deleted interview."},
	}
	checkSQLState(t, db.Create(&messages).Error, "")
	checkSQLState(t, db.Create(&model.ChatMessage{ChatId: 999, MessageText: "orphan"}).Error, "23503")
	checkSQLState(t, db.Delete(&messages[3]).Error, "")
	var matches []model.ChatMessage
	checkSQLState(t, db.Where("id_chat = ?", first.IdChat).
		Where("to_tsvector('english', message_text) @@ plainto_tsquery('english', ?)", "interview").
		Find(&matches).Error, "")
	if len(matches) != 1 || matches[0].IdChatMessage != messages[0].IdChatMessage {
		t.Fatalf("search matches = %+v", matches)
	}
}

func checkSQLState(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" && err == nil {
		return
	}
	var pgErr *pgconn.PgError
	if want == "" || !errors.As(err, &pgErr) || pgErr.Code != want {
		t.Fatalf("error = %v, want SQLSTATE %q", err, want)
	}
}
