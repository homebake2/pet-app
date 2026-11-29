package handlers

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"myauthservice/models"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Доработка «Вакцинаций»: валидация, события без времени, связи, повторы.

func TestValidateCreateVaccinationRequest_NewFields(t *testing.T) {
	nextDate := "2098-01-02"
	yes := true
	long101 := strings.Repeat("я", 101)
	long51 := strings.Repeat("x", 51)
	daily := "daily"
	weekly := "weekly"
	badTime := "9am"
	badUUID := "nope"
	badDate := "31.01.2026"

	valid := models.CreateVaccinationRequest{
		Name: "Rabies", AdministeredDate: strPtr("2024-01-01"), NextDate: &nextDate,
		VaccinationReminders: models.VaccinationReminders{AddReminder: &yes, ReminderRepeat: &daily},
		VaccinationDetails: models.VaccinationDetails{
			Manufacturer: strPtr(strings.Repeat("я", 100)), BatchNumber: strPtr(strings.Repeat("x", 50)),
			BatchExpiresOn: strPtr("2026-01-31"),
		},
	}
	assert.Empty(t, validateCreateVaccinationRequest(valid))
	assert.Empty(t, validateCreateVaccinationRequest(models.CreateVaccinationRequest{Name: "Rabies", AdministeredDate: strPtr("2024-01-01")}),
		"время введения опционально")
	assert.Empty(t, validateCreateVaccinationRequest(models.CreateVaccinationRequest{Name: "Rabies", ScheduledDate: &nextDate}),
		"запланированная — только название и плановая дата")

	cases := map[string]func(r *models.CreateVaccinationRequest){
		"manufacturer >100":       func(r *models.CreateVaccinationRequest) { r.Manufacturer = &long101 },
		"batch_number >50":        func(r *models.CreateVaccinationRequest) { r.BatchNumber = &long51 },
		"clinic >100":             func(r *models.CreateVaccinationRequest) { r.Clinic = &long101 },
		"veterinarian >100":       func(r *models.CreateVaccinationRequest) { r.Veterinarian = &long101 },
		"batch_expires_on формат": func(r *models.CreateVaccinationRequest) { r.BatchExpiresOn = &badDate },
		"неизвестный repeat":      func(r *models.CreateVaccinationRequest) { r.ReminderRepeat = &weekly },
		"repeat без напоминания":  func(r *models.CreateVaccinationRequest) { r.AddReminder = nil },
		"напоминание без плановой записи": func(r *models.CreateVaccinationRequest) { r.NextDate = nil },
		"reminder_time формат":            func(r *models.CreateVaccinationRequest) { r.ReminderTime = &badTime },
		"administered_time формат":        func(r *models.CreateVaccinationRequest) { r.AdministeredTime = &badTime },
		"planned_id uuid":                 func(r *models.CreateVaccinationRequest) { r.PlannedID = &badUUID },
		"обе даты":                        func(r *models.CreateVaccinationRequest) { r.ScheduledDate = &nextDate },
		"ни одной даты":                   func(r *models.CreateVaccinationRequest) { r.AdministeredDate = nil },
		"сведения у запланированной": func(r *models.CreateVaccinationRequest) {
			r.AdministeredDate, r.NextDate, r.ScheduledDate = nil, nil, &nextDate
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			req := valid
			mutate(&req)
			assert.NotEmpty(t, validateCreateVaccinationRequest(req))
		})
	}
}

func TestModels_VaccinationRepeatConversion(t *testing.T) {
	for repeat, days := range map[string]int64{"daily": 1, "every_2_days": 2, "every_3_days": 3} {
		got, ok := models.VaccinationRepeatDays(repeat)
		require.True(t, ok)
		assert.Equal(t, sql.NullInt64{Int64: days, Valid: true}, got)
		assert.Equal(t, repeat, models.VaccinationRepeatFromDays(got))
	}
	none, ok := models.VaccinationRepeatDays("none")
	require.True(t, ok)
	assert.False(t, none.Valid)
	assert.Equal(t, "none", models.VaccinationRepeatFromDays(sql.NullInt64{}))
	_, ok = models.VaccinationRepeatDays("weekly")
	assert.False(t, ok)
}

// Факт вакцинации: с временем — момент в поясе, без времени — календарная
// дата как полночь UTC; будущее — 400.
func TestVaccinationFactFields(t *testing.T) {
	moscow, err := time.LoadLocation("Europe/Moscow")
	require.NoError(t, err)
	now := time.Date(2024, 6, 10, 21, 30, 0, 0, time.UTC) // 11 июня 00:30 по Москве
	date := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		require.NoError(t, err)
		return d
	}

	got, hasTime, err := vaccinationFactFields(date("2024-06-10"), sql.NullString{String: "09:30", Valid: true}, moscow, now, "msg")
	require.NoError(t, err)
	assert.True(t, hasTime)
	assert.Equal(t, time.Date(2024, 6, 10, 6, 30, 0, 0, time.UTC), got)

	got, hasTime, err = vaccinationFactFields(date("2024-06-10"), sql.NullString{}, moscow, now, "msg")
	require.NoError(t, err)
	assert.False(t, hasTime)
	assert.Equal(t, time.Date(2024, 6, 10, 0, 0, 0, 0, time.UTC), got)

	// По Москве уже 11 июня: эта дата без времени допустима, 12-е — нет.
	_, _, err = vaccinationFactFields(date("2024-06-11"), sql.NullString{}, moscow, now, "msg")
	require.NoError(t, err)
	_, _, err = vaccinationFactFields(date("2024-06-12"), sql.NullString{}, moscow, now, "msg")
	var httpErr *reminderHTTPError
	require.ErrorAs(t, err, &httpErr)
	assert.Equal(t, http.StatusBadRequest, httpErr.status)
	// В UTC 11 июня ещё не наступило.
	_, _, err = vaccinationFactFields(date("2024-06-11"), sql.NullString{}, time.UTC, now, "msg")
	require.Error(t, err)

	_, _, err = vaccinationFactFields(date("2098-01-01"), sql.NullString{String: "10:00", Valid: true}, time.UTC, now, "msg")
	require.Error(t, err)
}

func TestValidateVaccinationExtraMoments_DatesAndMain(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2030, 1, d, 0, 0, 0, 0, time.UTC) }
	at := func(d, h int) time.Time { return time.Date(2030, 1, d, h, 0, 0, 0, time.UTC) }
	extra := func(d, h int, fresh bool) vaccinationExtraMoment {
		return vaccinationExtraMoment{date: day(d), moment: at(d, h), fresh: fresh}
	}
	main := at(20, 10)

	// Дата дополнительного равна next_date — допустимо при различных моментах.
	require.NoError(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(20, 8, true)}, day(20), &main, false, now))
	// Совпадение с основным.
	require.Error(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(20, 10, true)}, day(20), &main, false, now))
	// Позже next_date (по дате).
	require.Error(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(21, 8, true)}, day(20), &main, false, now))
	// Существующее (не fresh) проверяется только при смене next_date.
	require.NoError(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(25, 8, false)}, day(20), nil, false, now))
	require.Error(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(25, 8, false)}, day(20), nil, true, now))
	// Создаваемое в прошлом.
	require.Error(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{{date: day(1), moment: now.Add(-time.Hour), fresh: true}}, day(20), nil, false, now))
	// Совпадение между собой.
	require.Error(t, validateVaccinationExtraMoments([]vaccinationExtraMoment{extra(10, 8, true), extra(10, 8, true)}, day(20), nil, false, now))
}

func TestValidateImportVaccinationChains(t *testing.T) {
	vac := func(local, pet string, previous *string) models.ImportVaccination {
		return models.ImportVaccination{LocalID: local, PetLocalID: pet, PreviousVaccinationLocalID: previous}
	}
	pets := func(vs ...models.ImportVaccination) map[string]string {
		m := map[string]string{}
		for _, v := range vs {
			m[v.LocalID] = v.PetLocalID
		}
		return m
	}
	check := func(vs ...models.ImportVaccination) string { return validateImportVaccinationChains(vs, pets(vs...)) }

	assert.Empty(t, check(vac("a", "p", nil), vac("b", "p", strPtr("a")), vac("c", "p", strPtr("b"))))
	assert.NotEmpty(t, check(vac("a", "p", strPtr("a"))), "на себя")
	assert.NotEmpty(t, check(vac("a", "p", strPtr("zzz"))), "не найдена")
	assert.NotEmpty(t, check(vac("a", "p1", nil), vac("b", "p2", strPtr("a"))), "другой питомец")
	assert.NotEmpty(t, check(vac("a", "p", nil), vac("b", "p", strPtr("a")), vac("c", "p", strPtr("a"))), "два продолжения")
	assert.NotEmpty(t, check(vac("a", "p", strPtr("b")), vac("b", "p", strPtr("a"))), "цикл")
	assert.NotEmpty(t, check(vac("a", "p", strPtr("c")), vac("b", "p", strPtr("a")), vac("c", "p", strPtr("b"))), "цикл из трёх")
}

func TestValidateFactCalendarDate(t *testing.T) {
	today := time.Now().UTC()
	midnight := func(offset int) time.Time {
		return time.Date(today.Year(), today.Month(), today.Day()+offset, 0, 0, 0, 0, time.UTC)
	}
	assert.Empty(t, validateFactCalendarDate(midnight(0)))
	assert.Empty(t, validateFactCalendarDate(midnight(1)), "допуск до завтра по UTC")
	assert.NotEmpty(t, validateFactCalendarDate(midnight(2)))
	assert.NotEmpty(t, validateFactCalendarDate(midnight(0).Add(10*time.Hour)), "не календарная дата")
	assert.Empty(t, validateFactCalendarDate(midnight(-400)))
}

func TestEventDayKey(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	require.NoError(t, err)
	instant := time.Date(2024, 3, 10, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, "2024-03-10", eventDayKey(models.EventDB{Date: instant, HasTime: false}, auckland))
	assert.Equal(t, "2024-03-10", eventDayKey(models.EventDB{Date: instant, HasTime: true}, auckland), "13:00 по Окленду, тот же день")
	late := time.Date(2024, 3, 10, 20, 0, 0, 0, time.UTC)
	assert.Equal(t, "2024-03-11", eventDayKey(models.EventDB{Date: late, HasTime: true}, auckland))
	assert.Equal(t, "2024-03-10", eventDayKey(models.EventDB{Date: late, HasTime: false}, auckland))
}

// Массовое создание: невалидный набор и запрещённые поля отклоняются до
// обращения к БД.
func TestCreateVaccinationBulkHandler_Validation(t *testing.T) {
	petA, petB := uuid.NewString(), uuid.NewString()
	pets := func(ids ...string) []map[string]any {
		result := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			result = append(result, map[string]any{"pet_id": id})
		}
		return result
	}
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = uuid.NewString()
	}
	cases := map[string]map[string]any{
		"пустой pets":           {"pets": pets(), "name": "R", "administered_date": "2024-01-01"},
		"повтор":                {"pets": pets(petA, petA), "name": "R", "administered_date": "2024-01-01"},
		"не uuid":               {"pets": pets("nope"), "name": "R", "administered_date": "2024-01-01"},
		"более десяти":          {"pets": pets(eleven...), "name": "R", "administered_date": "2024-01-01"},
		"planned_id вне pets":   {"pets": pets(petA, petB), "name": "R", "administered_date": "2024-01-01", "planned_id": uuid.NewString()},
		"planned_id у плановой": {"pets": []map[string]any{{"pet_id": petA, "planned_id": uuid.NewString()}}, "name": "R", "scheduled_date": "2098-01-01"},
		"без name":              {"pets": pets(petA), "administered_date": "2024-01-01"},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)

			w := httptest.NewRecorder()
			CreateVaccinationBulkHandler(w, petRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", body, true))

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("без tz", func(t *testing.T) {
		mock := setupMockDB(t)
		expectTokensValid(mock, testUserID)
		w := httptest.NewRecorder()
		CreateVaccinationBulkHandler(w, petRequest(t, http.MethodPost, "/vaccinations/bulk", map[string]any{
			"pets": pets(petA), "name": "R", "administered_date": "2024-01-01",
		}, true))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("метод", func(t *testing.T) {
		w := httptest.NewRecorder()
		CreateVaccinationBulkHandler(w, petRequest(t, http.MethodGet, "/vaccinations/bulk?tz=UTC", nil, true))
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	})
}

// Отметка «выполнено» и её отмена: авторизация, метод и тело проверяются до
// чтения прививок.
func TestCompleteVaccinationsHandler_Validation(t *testing.T) {
	body := map[string]any{"ids": []string{testVaccinationID}, "performed_date": "2024-01-01"}
	t.Run("без токена", func(t *testing.T) {
		w := httptest.NewRecorder()
		CompleteVaccinationsHandler(w, petRequest(t, http.MethodPost, "/vaccinations/complete?tz=UTC", body, false))
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
	t.Run("метод GET", func(t *testing.T) {
		w := httptest.NewRecorder()
		CompleteVaccinationsHandler(w, petRequest(t, http.MethodGet, "/vaccinations/complete?tz=UTC", nil, true))
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
		w = httptest.NewRecorder()
		VaccinationByIDHandler(w, petRequest(t, http.MethodGet, "/vaccinations/"+testVaccinationID+"/uncomplete?tz=UTC", nil, true))
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
	})
	cases := map[string]map[string]any{
		"пустой ids": {"ids": []string{}, "performed_date": "2024-01-01"},
		"повтор ids": {"ids": []string{testVaccinationID, testVaccinationID}, "performed_date": "2024-01-01"},
		"без даты":   {"ids": []string{testVaccinationID}},
		"напоминание без следующей даты": {"ids": []string{testVaccinationID}, "performed_date": "2024-01-01", "add_reminder": true},
	}
	for name, invalid := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			w := httptest.NewRecorder()
			CompleteVaccinationsHandler(w, petRequest(t, http.MethodPost, "/vaccinations/complete?tz=UTC", invalid, true))
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Повторы напоминания в PATCH /reminder-plans не принимаются (400).
func TestUpdateReminderPlanHandler_RepeatRejected(t *testing.T) {
	for _, field := range []string{"repeat_interval_days", "repeat"} {
		t.Run(field, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			w := httptest.NewRecorder()
			r := petRequest(t, http.MethodPatch, "/reminder-plans/"+testNextPlanID+"?tz=UTC", map[string]any{
				"frequency_type": "once", "times": []string{"10:00"}, "start_date": "2098-01-01", field: 2,
			}, true)
			ReminderPlanByIDHandler(w, r)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		})
	}
}

// POST /events и PATCH /events/{id} не принимают has_time.
func TestEventHandlers_HasTimeRejected(t *testing.T) {
	t.Run("POST", func(t *testing.T) {
		mock := setupMockDB(t)
		expectTokensValid(mock, testUserID)
		w := httptest.NewRecorder()
		CreateEventHandler(w, eventRequest(t, http.MethodPost, "/events", map[string]any{
			"pet_ids": []string{testPetID}, "date": "2024-01-01T00:00:00Z", "type": "other",
			"value": map[string]any{"label": "x"}, "has_time": false,
		}, true))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	})
}
