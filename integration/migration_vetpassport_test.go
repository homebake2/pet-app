//go:build integration

package integration

import (
	"database/sql"
	"net/url"
	"os"
	"testing"

	"myauthservice/database"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	migrationTestDB = "pets_migration_test"
	// versionBeforeRework — последняя версия схемы до переработки Ветпаспорта.
	versionBeforeRework = 44
	versionAfterRework  = 45
)

// newMigrationDB создаёт пустую временную базу рядом с тестовой и возвращает
// соединение с ней и мигратор.
func newMigrationDB(t *testing.T) (*sql.DB, *migrate.Migrate) {
	t.Helper()
	drop := `DROP DATABASE IF EXISTS ` + migrationTestDB + ` WITH (FORCE)`
	_, err := database.DB.Exec(drop)
	require.NoError(t, err)
	_, err = database.DB.Exec(`CREATE DATABASE ` + migrationTestDB)
	require.NoError(t, err)

	dsn, err := url.Parse(os.Getenv("DATABASE_URL"))
	require.NoError(t, err)
	dsn.Path = "/" + migrationTestDB
	db, err := sql.Open("postgres", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		db.Close()
		_, err := database.DB.Exec(drop)
		assert.NoError(t, err)
	})

	source, err := iofs.New(os.DirFS("../database/migrations"), ".")
	require.NoError(t, err)
	driver, err := postgres.WithInstance(db, &postgres.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	require.NoError(t, err)
	return db, m
}

func queryString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var value sql.NullString
	require.NoError(t, db.QueryRow(query, args...).Scan(&value))
	return value.String
}

// Данные прежней модели переносятся в новую: расписание лекарства — в этап,
// болезни получают историю, прошедшие визиты — состояние «состоялся» и факт в
// календаре; откат и повторный накат проходят.
func TestMigration_VetpassportReworkMovesExistingData(t *testing.T) {
	db, m := newMigrationDB(t)
	require.NoError(t, m.Migrate(versionBeforeRework))

	const (
		user    = "11111111-1111-1111-1111-111111111111"
		pet     = "22222222-2222-2222-2222-222222222222"
		plan    = "33333333-3333-3333-3333-333333333333"
		daily   = "44444444-4444-4444-4444-444444444401"
		weekly  = "44444444-4444-4444-4444-444444444402"
		every   = "44444444-4444-4444-4444-444444444403"
		needed  = "44444444-4444-4444-4444-444444444404"
		disease = "55555555-5555-5555-5555-555555555501"
		past    = "66666666-6666-6666-6666-666666666601"
		today   = "66666666-6666-6666-6666-666666666602"
		future  = "66666666-6666-6666-6666-666666666603"
		deleted = "66666666-6666-6666-6666-666666666604"
	)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.Exec(query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO users (id, login, password) VALUES ($1, 'migration', 'x')`, user)
	exec(`INSERT INTO pet (id, user_id, name, species, body_condition) VALUES ($1, $2, 'Барсик', 'CAT', 'normal')`, pet, user)
	exec(`INSERT INTO reminder_plan (id, user_id, source, source_id, type, value, frequency_type, times, start_date, tz)
	      VALUES ($1, $2, 'medication', $3, 'medication', '{"name":"A"}', 'daily', '{08:00}', '2024-01-01', 'UTC')`, plan, user, daily)
	exec(`INSERT INTO reminder_plan_pet (plan_id, pet_id, position) VALUES ($1, $2, 1)`, plan, pet)

	medication := `INSERT INTO medication (id, pet_id, name, dosage, frequency_type, weekdays, interval_days, times, start_date, end_date, reminder_plan_id, user_id)
	               VALUES ($1, $2, 'A', '1', $3, $4, $5, $6, $7, $8, $9, $10)`
	exec(medication, daily, pet, "daily", nil, nil, `[{"time":"08:00","dose_note":"2 таб"},{"time":"20:00"}]`, "2024-01-01", "2024-02-01", plan, user)
	exec(medication, weekly, pet, "specific_days", `[1,3]`, nil, `[{"time":"09:00"}]`, "2024-01-01", nil, nil, user)
	exec(medication, every, pet, "every_n_days", nil, 3, `[{"time":"10:00"}]`, "2024-01-01", nil, nil, user)
	exec(medication, needed, pet, "as_needed", nil, nil, nil, nil, nil, nil, user)

	exec(`INSERT INTO disease (id, pet_id, name, diagnosed_date, status, user_id) VALUES ($1, $2, 'Отит', '2024-03-05', 'cured', $3)`, disease, pet, user)

	visit := `INSERT INTO vet_visit (id, pet_id, visit_date, reason, clinic, user_id, deleted_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`
	todayDate := queryString(t, db, `SELECT to_char((now() AT TIME ZONE 'UTC')::date, 'YYYY-MM-DD')`)
	exec(visit, past, pet, "2024-04-01", "Осмотр", "Айболит", user, nil)
	exec(visit, today, pet, todayDate, "Прививка", nil, nil, nil)
	exec(visit, future, pet, "2098-01-01", "Контроль", nil, user, nil)
	exec(visit, deleted, pet, "2024-04-02", "Удалённый", nil, user, "2024-05-01T00:00:00Z")

	require.NoError(t, m.Migrate(versionAfterRework))

	stage := func(id string) string {
		return queryString(t, db, `SELECT stages::text FROM medication WHERE id = $1`, id)
	}
	assert.JSONEq(t, `[{"frequency_type":"daily","times":[{"time":"08:00","dose_note":"2 таб"},{"time":"20:00"}]}]`, stage(daily))
	assert.JSONEq(t, `[{"frequency_type":"specific_days","weekdays":[1,3],"times":[{"time":"09:00"}]}]`, stage(weekly))
	assert.JSONEq(t, `[{"frequency_type":"every_n_days","interval_days":3,"times":[{"time":"10:00"}]}]`, stage(every))
	state := func(id string) string {
		return queryString(t, db, `SELECT concat_ws('|', as_needed, start_date, end_date, stages IS NULL, reminders_enabled, finished_on IS NULL) FROM medication WHERE id = $1`, id)
	}
	assert.Equal(t, "f|2024-01-01|2024-02-01|f|t|t", state(daily))
	assert.Equal(t, "f|2024-01-01|f|f|t", state(weekly))
	assert.Equal(t, "t|t|f|t", state(needed))

	assert.Equal(t, "f|cured|2024-03-05", queryString(t, db, `
		SELECT concat_ws('|', d.is_chronic, h.status, h.date) FROM disease d JOIN disease_state_change h ON h.disease_id = d.id WHERE d.id = $1`, disease))

	fact := func(id string) string {
		return queryString(t, db, `
			SELECT concat_ws('|', v.completed_at = v.created_at, e.type, to_char(e.date_time AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'),
			                 e.has_time, e.user_id, ep.pet_id, e.value::text)
			FROM vet_visit v JOIN event e ON e.id = v.event_id JOIN event_pet ep ON ep.event_id = e.id WHERE v.id = $1`, id)
	}
	assert.Equal(t, "t|vet_visit|2024-04-01 00:00|f|"+user+"|"+pet+`|{"clinic": "Айболит", "reason": "Осмотр"}`, fact(past))
	// Автора у записи нет — факт принадлежит владельцу питомца.
	assert.Equal(t, "t|vet_visit|"+todayDate+" 00:00|f|"+user+"|"+pet+`|{"reason": "Прививка"}`, fact(today))
	untouched := func(id string) string {
		return queryString(t, db, `SELECT concat_ws('|', completed_at IS NULL, event_id IS NULL, visit_time IS NULL, cost IS NULL) FROM vet_visit WHERE id = $1`, id)
	}
	assert.Equal(t, "t|t|t|t", untouched(future))
	assert.Equal(t, "t|t|t|t", untouched(deleted))
	assert.Equal(t, "2", queryString(t, db, `SELECT COUNT(*) FROM event`))
	assert.Equal(t, "0", queryString(t, db, `SELECT COUNT(*) FROM information_schema.columns WHERE table_name = 'pet' AND column_name = 'body_condition'`))
	assert.Equal(t, "0", queryString(t, db, `SELECT COUNT(*) FROM information_schema.columns WHERE table_name = 'medication' AND column_name = 'frequency_type'`))

	// Откат восстанавливает прежние колонки расписания из первого этапа.
	require.NoError(t, m.Migrate(versionBeforeRework))
	assert.Equal(t, "daily|2024-01-01", queryString(t, db, `SELECT concat_ws('|', frequency_type, start_date) FROM medication WHERE id = $1`, daily))
	assert.Equal(t, "[1, 3]", queryString(t, db, `SELECT weekdays::text FROM medication WHERE id = $1`, weekly))
	assert.Equal(t, "3", queryString(t, db, `SELECT interval_days FROM medication WHERE id = $1`, every))
	assert.Equal(t, "as_needed", queryString(t, db, `SELECT frequency_type FROM medication WHERE id = $1`, needed))
	assert.Equal(t, "0", queryString(t, db, `SELECT COUNT(*) FROM event`))
	require.NoError(t, m.Up())
}
