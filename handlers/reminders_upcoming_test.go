package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/database"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GET /reminders/upcoming возвращает в каждом элементе value настроек
// напоминания (у дополнительных напоминаний вакцинации — name и
// vaccination_date) и repeat_index = 0.
func TestGetUpcomingRemindersHandler_ReturnsValue(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	reminderID := "55555555-5555-4555-8555-555555555555"
	planID := "66666666-6666-4666-8666-666666666666"
	mock.ExpectQuery(reminderCalendarQuery).
		WithArgs(testUserID, sqlmock.AnyArg(), 64).
		WillReturnRows(sqlmock.NewRows(reminderCalendarColumns).
			AddRow(reminderID, planID, time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC), nil, nil, "vaccination",
				[]byte(`{"name":"Rabies","vaccination_date":"2030-02-01"}`), "vaccination_extra", "Rabies", 1, testUserID, nil, "UTC", nil))
	mock.ExpectQuery(`SELECT link\.plan_id, pet\.id, pet\.name, pet\.species\s+FROM reminder_plan_pet link`).
		WillReturnRows(sqlmock.NewRows([]string{"plan_id", "id", "name", "species"}).
			AddRow(planID, testPetID, "Rex", "DOG"))
	mock.ExpectQuery(reminderCalendarQuery).
		WillReturnRows(sqlmock.NewRows(reminderCalendarColumns))

	w := httptest.NewRecorder()
	GetUpcomingRemindersHandler(w, eventRequest(t, http.MethodGet, "/reminders/upcoming", nil, true))

	require.Equalf(t, http.StatusOK, w.Code, "%s", w.Body.String())
	var resp struct {
		Items []struct {
			ID          string `json:"id"`
			Type        string `json:"type"`
			RepeatIndex int    `json:"repeat_index"`
			Value       struct {
				Name            string `json:"name"`
				VaccinationDate string `json:"vaccination_date"`
			} `json:"value"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Items, 1)
	assert.Equal(t, reminderID, resp.Items[0].ID)
	assert.Equal(t, "vaccination", resp.Items[0].Type)
	assert.Equal(t, 0, resp.Items[0].RepeatIndex)
	assert.Equal(t, "Rabies", resp.Items[0].Value.Name)
	assert.Equal(t, "2030-02-01", resp.Items[0].Value.VaccinationDate)
}

// Повторы напоминания на следующую вакцинацию: у будущего напоминания —
// само напоминание и 14 повторов, у наступившего незакрытого — только
// будущие повторы; сортировка по моменту, затем по id и repeat_index.
func TestBuildUpcomingItems_Repeats(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	repeating := func(id string, remindAt time.Time, days int64) database.ReminderCalendarRow {
		return database.ReminderCalendarRow{
			ID: uuid.MustParse(id), PlanID: uuid.MustParse(testNextPlanID), RemindAt: remindAt,
			Type: "vaccination", Value: json.RawMessage(`{"name":"Rabies"}`),
			RepeatIntervalDays: sql.NullInt64{Int64: days, Valid: true}, PlanTZ: "UTC",
		}
	}
	future := repeating("55555555-5555-4555-8555-555555555555", now.Add(48*time.Hour), 1)
	past := repeating("66666666-6666-4666-8666-666666666666", now.Add(-36*time.Hour), 1)
	plain := database.ReminderCalendarRow{
		ID: uuid.MustParse("77777777-7777-4777-8777-777777777777"), PlanID: uuid.MustParse(testNextPlanID),
		RemindAt: now.Add(time.Hour), Type: "other", Value: json.RawMessage(`{"label":"x"}`), PlanTZ: "UTC",
	}

	items := buildUpcomingItems([]database.ReminderCalendarRow{plain, future}, []database.ReminderCalendarRow{past}, now, 64)

	// plain (1) + future (1 + 14) + past: повторы k=2..14 (k=1 уже в прошлом) = 13.
	require.Len(t, items, 1+15+13)
	assert.Equal(t, plain.ID.String(), items[0].ID)
	assert.Equal(t, 0, items[0].RepeatIndex)
	assert.Equal(t, past.ID.String(), items[1].ID)
	assert.Equal(t, 2, items[1].RepeatIndex)
	assert.Equal(t, "2030-01-11T00:00:00Z", items[1].RemindAt)
	for i := 1; i < len(items); i++ {
		assert.LessOrEqual(t, items[i-1].RemindAt, items[i].RemindAt)
		assert.GreaterOrEqual(t, items[i].RemindAt, now.Format(time.RFC3339))
	}

	limited := buildUpcomingItems([]database.ReminderCalendarRow{plain, future}, []database.ReminderCalendarRow{past}, now, 5)
	assert.Len(t, limited, 5)
}

// Повторы считаются по местному времени пояса настроек: время суток
// сохраняется при переходе на зимнее время.
func TestReminderRepeatMoments_KeepsLocalTimeAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	remindAt := time.Date(2030, 10, 26, 9, 0, 0, 0, loc)

	moments := reminderRepeatMoments(remindAt, 1, loc)

	require.Len(t, moments, reminderRepeatsMax)
	// Переход на зимнее время 27.10: 09:00 по Берлину остаётся 09:00.
	assert.True(t, moments[0].Equal(time.Date(2030, 10, 27, 9, 0, 0, 0, loc)))
	assert.Equal(t, 8, moments[0].UTC().Hour())
	assert.Equal(t, 7, remindAt.UTC().Hour()) // 07:00Z до перехода
	moments3 := reminderRepeatMoments(remindAt, 3, loc)
	assert.True(t, moments3[0].Equal(time.Date(2030, 10, 29, 9, 0, 0, 0, loc)))
	assert.True(t, moments3[13].Equal(time.Date(2030, 12, 7, 9, 0, 0, 0, loc)))
}
