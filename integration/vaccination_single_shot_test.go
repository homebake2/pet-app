//go:build integration

package integration

import (
	"net/http"
	"testing"

	"myauthservice/database"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Одна запись — одна прививка: запланированная либо сделанная.

type singleShot struct {
	ID               string  `json:"id"`
	PetID            string  `json:"pet_id"`
	Name             string  `json:"name"`
	ScheduledDate    *string `json:"scheduled_date"`
	AdministeredDate *string `json:"administered_date"`
	Clinic           *string `json:"clinic"`
	ReminderPlanID   *string `json:"reminder_plan_id"`
	ReminderTime     *string `json:"reminder_time"`
	ReminderRepeat   string  `json:"reminder_repeat"`
	PreviousID       *string `json:"previous_vaccination_id"`
	HasSuccessor     bool    `json:"has_successor"`
	BatchID          *string `json:"batch_id"`
	EventID          *string `json:"administered_event_id"`
	ExtraReminders   []struct {
		Date string `json:"date"`
	} `json:"extra_reminders"`
}

func listSingleShots(t *testing.T, token, petID string) []singleShot {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/pet/"+petID+"/vaccinations", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []singleShot `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

func planVaccinationBulk(t *testing.T, token string, petIDs ...string) []string {
	t.Helper()
	pets := make([]map[string]any, 0, len(petIDs))
	for _, id := range petIDs {
		pets = append(pets, map[string]any{"pet_id": id})
	}
	resp := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
		"pets": pets, "name": "Rabies", "scheduled_date": futureDate(10), "add_reminder": true,
		"reminder_repeat": "daily", "extra_reminders": []map[string]any{{"date": futureDate(5), "time": "10:00"}},
	}, token)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	var body struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	resp.decode(t, &body)
	ids := make([]string, 0, len(body.Items))
	for _, item := range body.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

// Запланированные вместе отмечаются одной отметкой со следующей прививкой;
// отмена отметки возвращает план и напоминания и убирает следующую.
func TestVaccinationSingleShot_CompleteAndUncomplete(t *testing.T) {
	resetDB(t)
	token := registerUser(t, uniqueLogin(t), "password123").AccessToken
	first, second := createPet(t, token, "Барсик"), createPet(t, token, "Мурка")
	ids := planVaccinationBulk(t, token, first, second)

	planned := listSingleShots(t, token, first)
	require.Len(t, planned, 1)
	require.Nil(t, planned[0].AdministeredDate)
	require.Nil(t, planned[0].EventID)
	require.NotNil(t, planned[0].ReminderPlanID)
	require.NotNil(t, planned[0].BatchID)
	assert.Equal(t, *planned[0].BatchID, *listSingleShots(t, token, second)[0].BatchID)

	// Напоминание на плановую дату не отмечается через напоминания.
	_, err := database.DB.Exec(`UPDATE reminder SET remind_at = now() - interval '1 hour' WHERE plan_id = $1`, *planned[0].ReminderPlanID)
	require.NoError(t, err)
	reminderID := queryString(t, database.DB, `SELECT id FROM reminder WHERE plan_id = $1`, *planned[0].ReminderPlanID)
	resp := doRequest(t, http.MethodPost, "/reminders/"+reminderID+"/complete", map[string]any{"done": true}, token)
	require.Equalf(t, http.StatusConflict, resp.status, "%s", resp.body)

	body := map[string]any{"ids": ids, "performed_date": futureDate(0), "clinic": "Айболит", "next_date": futureDate(365), "add_reminder": true}
	resp = doRequest(t, http.MethodPost, "/vaccinations/complete?tz=UTC", body, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)

	items := listSingleShots(t, token, first)
	require.Len(t, items, 2)
	next, done := items[0], items[1]
	require.Nil(t, next.AdministeredDate)
	require.Equal(t, done.ID, *next.PreviousID)
	require.NotNil(t, next.BatchID)
	require.NotNil(t, next.ReminderPlanID)
	require.Equal(t, "Айболит", *done.Clinic)
	require.NotNil(t, done.EventID)
	require.Nil(t, done.ReminderPlanID)
	require.Empty(t, done.ExtraReminders)
	require.True(t, done.HasSuccessor)

	resp = doRequest(t, http.MethodPost, "/vaccinations/complete?tz=UTC", body, token)
	require.Equalf(t, http.StatusConflict, resp.status, "%s", resp.body)

	resp = doRequest(t, http.MethodPost, "/vaccinations/"+done.ID+"/uncomplete?tz=UTC", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	items = listSingleShots(t, token, first)
	require.Len(t, items, 1)
	restored := items[0]
	require.Nil(t, restored.AdministeredDate)
	require.Nil(t, restored.Clinic)
	require.Nil(t, restored.EventID)
	require.NotNil(t, restored.ReminderPlanID)
	require.Equal(t, "daily", restored.ReminderRepeat)
	require.Len(t, restored.ExtraReminders, 1)
	// Остальные питомцы отметки не затронуты.
	require.Len(t, listSingleShots(t, token, second), 2)
}

// Сделанная вместо запланированной (planned_id), удаление вместе со следующей и
// правка поля чужого состояния.
func TestVaccinationSingleShot_PlannedIDAndDelete(t *testing.T) {
	resetDB(t)
	token := registerUser(t, uniqueLogin(t), "password123").AccessToken
	petID := createPet(t, token, "Барсик")
	planned := planVaccinationBulk(t, token, petID)[0]

	resp := doRequest(t, http.MethodPatch, "/vaccinations/"+planned+"?tz=UTC", map[string]any{"clinic": "Айболит"}, token)
	require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)

	request := map[string]any{"name": "Rabies", "administered_date": futureDate(0), "planned_id": planned, "next_date": futureDate(365)}
	headers := map[string]string{"Idempotency-Key": uuidOther()}
	resp = doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", request, token, headers)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	resp = doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", request, token, headers)
	require.Equalf(t, http.StatusCreated, resp.status, "повтор: %s", resp.body)

	items := listSingleShots(t, token, petID)
	require.Len(t, items, 2)
	require.Equal(t, planned, items[1].ID)
	require.NotNil(t, items[1].AdministeredDate)

	resp = doRequest(t, http.MethodDelete, "/vaccinations/"+planned+"?delete_planned_next=true", nil, token)
	require.Equalf(t, http.StatusNoContent, resp.status, "%s", resp.body)
	require.Empty(t, listSingleShots(t, token, petID))
	assert.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

// Прежние записи переносятся в новую модель без потери прививок и напоминаний.
func TestMigration_VaccinationSingleShot(t *testing.T) {
	db, m := newMigrationDB(t)
	require.NoError(t, m.Migrate(versionAfterRework))

	const (
		user      = "11111111-1111-1111-1111-111111111111"
		pet       = "22222222-2222-2222-2222-222222222222"
		plan      = "33333333-3333-3333-3333-333333333333"
		active    = "44444444-4444-4444-4444-444444444401"
		completed = "44444444-4444-4444-4444-444444444402"
	)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.Exec(query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO users (id, login, password) VALUES ($1, 'migration', 'x')`, user)
	exec(`INSERT INTO pet (id, user_id, name, species) VALUES ($1, $2, 'Барсик', 'CAT')`, pet, user)
	exec(`INSERT INTO reminder_plan (id, user_id, source, source_id, type, value, frequency_type, times, start_date, tz)
	      VALUES ($1, $2, 'vaccination', $3, 'vaccination', '{"name":"A"}', 'once', '{09:00}', '2098-01-01', 'UTC')`, plan, user, active)
	exec(`INSERT INTO vaccination (id, pet_id, name, administered_date, next_date, next_plan_id, user_id)
	      VALUES ($1, $2, 'A', '2024-01-01', '2098-01-01', $3, $4)`, active, pet, plan, user)
	exec(`INSERT INTO vaccination (id, pet_id, name, administered_date, completed_at, completed_on, user_id)
	      VALUES ($1, $2, 'B', '2023-01-01', now(), '2024-02-02', $3)`, completed, pet, user)

	require.NoError(t, m.Up())

	planned := `SELECT id FROM vaccination WHERE previous_vaccination_id = $1`
	successor := queryString(t, db, planned, active)
	require.NotEmpty(t, successor)
	assert.Equal(t, "2098-01-01", queryString(t, db, `SELECT to_char(scheduled_date, 'YYYY-MM-DD') FROM vaccination WHERE id = $1 AND administered_date IS NULL`, successor))
	assert.Equal(t, plan, queryString(t, db, `SELECT reminder_plan_id FROM vaccination WHERE id = $1`, successor))
	assert.Empty(t, queryString(t, db, `SELECT reminder_plan_id FROM vaccination WHERE id = $1`, active))
	assert.Equal(t, successor, queryString(t, db, `SELECT source_id FROM reminder_plan WHERE id = $1`, plan))
	assert.Equal(t, "2024-02-02", queryString(t, db, `SELECT to_char(administered_date, 'YYYY-MM-DD') FROM vaccination WHERE previous_vaccination_id = $1`, completed))

	require.NoError(t, m.Migrate(versionAfterRework))
	assert.Equal(t, "2098-01-01", queryString(t, db, `SELECT to_char(next_date, 'YYYY-MM-DD') FROM vaccination WHERE id = $1`, active))
	require.NoError(t, m.Up())
}
