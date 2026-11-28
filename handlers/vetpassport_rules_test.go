package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/models"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testVisitMoment(t *testing.T, date, timeOfDay string) visitMoment {
	t.Helper()
	m := visitMoment{date: mustParseDate(t, date)}
	if timeOfDay != "" {
		m.timeOfDay = sql.NullString{String: timeOfDay, Valid: true}
	}
	return m
}

func TestVisitMoment(t *testing.T) {
	moscow, err := time.LoadLocation("Europe/Moscow")
	require.NoError(t, err)
	now := mustRFC3339("2026-11-26T12:00:00Z") // 15:00 по Москве

	reached := map[string]struct {
		date, time string
		want       bool
	}{
		"вчера":                 {"2026-11-25", "", true},
		"сегодня без времени":   {"2026-11-26", "", true},
		"завтра без времени":    {"2026-11-27", "", false},
		"сегодня прошедшее":     {"2026-11-26", "14:59", true},
		"сегодня ровно сейчас":  {"2026-11-26", "15:00", true},
		"сегодня позднее":       {"2026-11-26", "15:01", false},
		"завтра с ранним часом": {"2026-11-27", "00:00", false},
	}
	for name, c := range reached {
		assert.Equal(t, c.want, testVisitMoment(t, c.date, c.time).reached(moscow, now), name)
	}

	timed := testVisitMoment(t, "2026-12-01", "10:00")
	assert.True(t, timed.allowsReminder(mustRFC3339("2026-12-01T07:00:00Z"), moscow), "в момент визита")
	assert.False(t, timed.allowsReminder(mustRFC3339("2026-12-01T07:01:00Z"), moscow))
	dateOnly := testVisitMoment(t, "2026-12-01", "")
	assert.True(t, dateOnly.allowsReminder(mustRFC3339("2026-12-01T20:59:00Z"), moscow), "до конца дня визита")
	assert.False(t, dateOnly.allowsReminder(mustRFC3339("2026-12-01T21:00:00Z"), moscow))

	// Визит без времени для сравнения моментов — конец своего дня.
	assert.Greater(t, dateOnly.orderKey(), timed.orderKey())
	assert.Greater(t, testVisitMoment(t, "2026-12-02", "00:00").orderKey(), dateOnly.orderKey())
}

// Перенос напоминания вместе с визитом: «настенные часы» сдвигаются на ту же
// величину, что и якорь визита.
func TestShiftedReminder(t *testing.T) {
	cases := []struct {
		name               string
		oldDate, oldTime   string
		newDate, newTime   string
		date, timeOfDay    string
		wantDate, wantTime string
	}{
		{"дата и время", "2026-12-10", "10:00", "2026-12-13", "12:30", "2026-12-09", "20:00", "2026-12-12", "22:30"},
		{"переход через полночь", "2026-12-10", "10:00", "2026-12-10", "08:00", "2026-12-10", "01:00", "2026-12-09", "23:00"},
		{"без времени — только дата", "2026-12-10", "", "2026-12-12", "", "2026-12-09", "20:00", "2026-12-11", "20:00"},
		{"время появилось — только дата", "2026-12-10", "", "2026-12-11", "09:00", "2026-12-09", "20:00", "2026-12-10", "20:00"},
		{"время убрано — только дата", "2026-12-10", "09:00", "2026-12-10", "", "2026-12-09", "20:00", "2026-12-09", "20:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			date, timeOfDay := shiftedReminder(mustParseDate(t, c.date), c.timeOfDay, testVisitMoment(t, c.oldDate, c.oldTime), testVisitMoment(t, c.newDate, c.newTime))
			assert.Equal(t, c.wantDate, date.Format("2006-01-02"))
			assert.Equal(t, c.wantTime, timeOfDay)
		})
	}
}

func TestParseVisitReminders(t *testing.T) {
	item := models.VetVisitReminderInput{Date: "2026-12-01", Time: "10:00:30"}
	parsed, msg := parseVisitReminders([]models.VetVisitReminderInput{item}, false)
	require.Empty(t, msg)
	assert.Equal(t, "10:00", parsed[0].timeOfDay)

	id := uuid.NewString()
	withPlan := models.VetVisitReminderInput{PlanID: &id, Date: "2026-12-01", Time: "10:00"}
	_, msg = parseVisitReminders([]models.VetVisitReminderInput{withPlan}, false)
	assert.NotEmpty(t, msg, "plan_id при создании")
	_, msg = parseVisitReminders([]models.VetVisitReminderInput{withPlan, withPlan}, true)
	assert.NotEmpty(t, msg, "повтор plan_id")
	_, msg = parseVisitReminders([]models.VetVisitReminderInput{item, item, item, item}, false)
	assert.NotEmpty(t, msg, "больше трёх")
	_, msg = parseVisitReminders([]models.VetVisitReminderInput{{Date: "01.12.2026", Time: "10:00"}}, false)
	assert.NotEmpty(t, msg)
	_, msg = parseVisitReminders([]models.VetVisitReminderInput{{Date: "2026-12-01", Time: "25:00"}}, false)
	assert.NotEmpty(t, msg)
}

// Формат запросов визита проверяется до обращения к БД.
func TestVetVisitHandlers_RejectMalformedRequests(t *testing.T) {
	cost := -1.0
	tooMany := make([]string, 11)
	for i := range tooMany {
		tooMany[i] = uuid.NewString()
	}
	duplicate := uuid.NewString()
	valid := models.CreateVetVisitRequest{VisitDate: "2098-01-01", Reason: "Осмотр"}
	mutate := func(f func(*models.CreateVetVisitRequest)) models.CreateVetVisitRequest {
		req := valid
		f(&req)
		return req
	}
	cases := map[string]models.CreateVetVisitRequest{
		"без причины":                mutate(func(r *models.CreateVetVisitRequest) { r.Reason = " " }),
		"время не HH:MM":             mutate(func(r *models.CreateVetVisitRequest) { r.VisitTime = strPtr("9 утра") }),
		"отрицательная цена":         mutate(func(r *models.CreateVetVisitRequest) { r.Cost = &cost }),
		"одиннадцать болезней":       mutate(func(r *models.CreateVetVisitRequest) { r.DiseaseIDs = tooMany }),
		"повтор болезни":             mutate(func(r *models.CreateVetVisitRequest) { r.DiseaseIDs = []string{duplicate, duplicate} }),
		"новая болезнь без названия": mutate(func(r *models.CreateVetVisitRequest) { r.NewDisease = &models.VetVisitNewDisease{} }),
		"десять болезней и новая": mutate(func(r *models.CreateVetVisitRequest) {
			r.DiseaseIDs, r.NewDisease = tooMany[:10], &models.VetVisitNewDisease{Name: "Отит"}
		}),
		"plan_id при создании": mutate(func(r *models.CreateVetVisitRequest) {
			r.Reminders = []models.VetVisitReminderInput{{PlanID: &duplicate, Date: "2098-01-01", Time: "09:00"}}
		}),
		"повторный приём без даты": mutate(func(r *models.CreateVetVisitRequest) { r.FollowUp = &models.VetVisitFollowUp{} }),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			w := httptest.NewRecorder()
			CreateVetVisitHandler(w, petRequest(t, http.MethodPost, "/pet/"+testPetID+"/vet-visits?tz=UTC", body, true), uuid.MustParse(testPetID))
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	t.Run("без tz", func(t *testing.T) {
		mock := setupMockDB(t)
		expectTokensValid(mock, testUserID)
		w := httptest.NewRecorder()
		CreateVetVisitHandler(w, petRequest(t, http.MethodPost, "/pet/"+testPetID+"/vet-visits", valid, true), uuid.MustParse(testPetID))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestMedicationHandlers_RejectMalformedRequests(t *testing.T) {
	valid := models.CreateMedicationRequest{
		Name: "Амоксициллин", Dosage: "1 таб", AsNeeded: boolPtr(false),
		StartDate: strPtr("2098-01-01"), Stages: dailyStages("08:00"),
	}
	mutate := func(f func(*models.CreateMedicationRequest)) models.CreateMedicationRequest {
		req := valid
		f(&req)
		return req
	}
	cases := map[string]models.CreateMedicationRequest{
		"без as_needed":             mutate(func(r *models.CreateMedicationRequest) { r.AsNeeded = nil }),
		"as_needed с напоминаниями": {Name: "x", Dosage: "y", AsNeeded: boolPtr(true), AddReminders: boolPtr(true)},
		"без этапов":                mutate(func(r *models.CreateMedicationRequest) { r.Stages = nil }),
		"неверный vet_visit_id":     mutate(func(r *models.CreateMedicationRequest) { r.VetVisitID = strPtr("x") }),
		"неверный disease_id":       mutate(func(r *models.CreateMedicationRequest) { r.DiseaseIDs = []string{"x"} }),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			w := httptest.NewRecorder()
			CreateMedicationHandler(w, petRequest(t, http.MethodPost, "/pet/"+testPetID+"/medications?tz=UTC", body, true), uuid.MustParse(testPetID))
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}

	for name, path := range map[string]string{
		"создание без tz": "/pet/" + testPetID + "/medications",
		"список без tz":   "/pet/" + testPetID + "/medications",
	} {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			w := httptest.NewRecorder()
			if name == "список без tz" {
				GetPetMedicationsHandler(w, petRequest(t, http.MethodGet, path, nil, true), uuid.MustParse(testPetID))
			} else {
				CreateMedicationHandler(w, petRequest(t, http.MethodPost, path, valid, true), uuid.MustParse(testPetID))
			}
			assert.Equal(t, http.StatusBadRequest, w.Code)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestValidateCreateDiseaseRequest(t *testing.T) {
	base := models.CreateDiseaseRequest{Name: "Артрит", DiagnosedDate: "2024-03-01", Status: "active"}
	with := func(f func(*models.CreateDiseaseRequest)) models.CreateDiseaseRequest {
		req := base
		f(&req)
		return req
	}
	assert.Empty(t, validateCreateDiseaseRequest(base))
	assert.Empty(t, validateCreateDiseaseRequest(with(func(r *models.CreateDiseaseRequest) { r.Status, r.IsChronic = "remission", boolPtr(true) })))
	assert.Empty(t, validateCreateDiseaseRequest(with(func(r *models.CreateDiseaseRequest) { r.Status, r.ResolvedDate = "cured", strPtr("2024-03-01") })))

	invalid := map[string]models.CreateDiseaseRequest{
		"remission у нехронической":   with(func(r *models.CreateDiseaseRequest) { r.Status = "remission" }),
		"resolved_date не у cured":    with(func(r *models.CreateDiseaseRequest) { r.ResolvedDate = strPtr("2024-04-01") }),
		"resolved_date до диагноза":   with(func(r *models.CreateDiseaseRequest) { r.Status, r.ResolvedDate = "cured", strPtr("2024-02-29") }),
		"неверный status_date":        with(func(r *models.CreateDiseaseRequest) { r.StatusDate = strPtr("вчера") }),
		"неизвестный статус":          with(func(r *models.CreateDiseaseRequest) { r.Status = "ill" }),
		"название длиннее ста знаков": with(func(r *models.CreateDiseaseRequest) { r.Name = string(make([]rune, 101)) }),
	}
	for name, req := range invalid {
		assert.NotEmpty(t, validateCreateDiseaseRequest(req), name)
	}
}

// Длины считаются в символах, а не в байтах.
func TestTextLimitsCountRunes(t *testing.T) {
	cyrillic := make([]rune, 100)
	for i := range cyrillic {
		cyrillic[i] = 'я'
	}
	assert.True(t, isRequiredText(string(cyrillic), 100))
	assert.False(t, isRequiredText(string(cyrillic)+"я", 100))
}

func TestDiseaseUpdateFrom(t *testing.T) {
	current := models.DiseaseDB{Name: "Артрит", DiagnosedDate: mustParseDate(t, "2024-03-01"), Status: "active"}

	update, stateDate, msg := diseaseUpdateFrom(current, models.UpdateDiseaseRequest{Status: strPtr("active")})
	require.Empty(t, msg, "тот же статус без status_date")
	assert.Nil(t, stateDate)
	assert.Nil(t, update.Status)

	_, _, msg = diseaseUpdateFrom(current, models.UpdateDiseaseRequest{Status: strPtr("cured")})
	assert.NotEmpty(t, msg, "смена статуса без status_date")

	update, stateDate, msg = diseaseUpdateFrom(current, models.UpdateDiseaseRequest{
		Status: strPtr("cured"), StatusDate: strPtr("2024-05-01"), ResolvedDate: strPtr("2024-05-01"),
	})
	require.Empty(t, msg)
	require.NotNil(t, stateDate)
	assert.True(t, update.ResolvedDate.Valid)

	cured := current
	cured.Status = "cured"
	cured.ResolvedDate = sql.NullTime{Time: mustParseDate(t, "2024-05-01"), Valid: true}
	update, _, msg = diseaseUpdateFrom(cured, models.UpdateDiseaseRequest{Status: strPtr("active"), StatusDate: strPtr("2024-06-01")})
	require.Empty(t, msg)
	assert.False(t, update.ResolvedDate.Valid, "уход из cured очищает дату выздоровления")

	update, _, msg = diseaseUpdateFrom(cured, models.UpdateDiseaseRequest{Name: strPtr("Артроз")})
	require.Empty(t, msg)
	assert.True(t, update.ResolvedDate.Valid, "дата выздоровления сохраняется")
	update, _, msg = diseaseUpdateFrom(cured, models.UpdateDiseaseRequest{ResolvedDate: strPtr("")})
	require.Empty(t, msg)
	assert.False(t, update.ResolvedDate.Valid)

	_, _, msg = diseaseUpdateFrom(cured, models.UpdateDiseaseRequest{DiagnosedDate: strPtr("2024-07-01")})
	assert.NotEmpty(t, msg, "диагноз позже выздоровления")

	remission := current
	remission.Status, remission.IsChronic = "remission", true
	_, _, msg = diseaseUpdateFrom(remission, models.UpdateDiseaseRequest{IsChronic: boolPtr(false)})
	assert.NotEmpty(t, msg, "нельзя снять is_chronic у болезни в ремиссии")
	_, stateDate, msg = diseaseUpdateFrom(remission, models.UpdateDiseaseRequest{IsChronic: boolPtr(false), Status: strPtr("active"), StatusDate: strPtr("2024-06-01")})
	require.Empty(t, msg)
	assert.NotNil(t, stateDate)
}

func TestEventMedicationAllowed(t *testing.T) {
	pet, other := uuid.New(), uuid.New()
	medicines := json.RawMessage(`{"category":"medicines","price":100}`)
	food := json.RawMessage(`{"category":"food","price":100}`)

	assert.True(t, eventMedicationAllowed("medication", nil, []uuid.UUID{pet}, pet))
	assert.False(t, eventMedicationAllowed("medication", nil, []uuid.UUID{other}, pet))
	assert.False(t, eventMedicationAllowed("medication", nil, []uuid.UUID{pet, other}, pet))
	assert.True(t, eventMedicationAllowed("purchase", medicines, []uuid.UUID{other, pet}, pet))
	assert.False(t, eventMedicationAllowed("purchase", medicines, []uuid.UUID{other}, pet))
	assert.False(t, eventMedicationAllowed("purchase", food, []uuid.UUID{pet}, pet))
	assert.False(t, eventMedicationAllowed("feeding", nil, []uuid.UUID{pet}, pet))
}

func TestValidateVisitChains(t *testing.T) {
	visit := func(id, previous string) models.ImportVetVisit {
		v := models.ImportVetVisit{LocalID: id}
		if previous != "" {
			v.PreviousVisitLocalID = &previous
		}
		return v
	}
	assert.Empty(t, validateVisitChains([]models.ImportVetVisit{visit("a", ""), visit("b", "a"), visit("c", "b"), visit("d", "a")}))
	assert.NotEmpty(t, validateVisitChains([]models.ImportVetVisit{visit("a", "c"), visit("b", "a"), visit("c", "b")}))
}

func TestMedicationListLess(t *testing.T) {
	older, newer := mustRFC3339("2024-01-01T00:00:00Z"), mustRFC3339("2024-02-01T00:00:00Z")
	active := func(next string) models.MedicationResponse {
		r := models.MedicationResponse{}
		if next != "" {
			r.NextDose = &next
		}
		return r
	}
	done := func(finished, end string) models.MedicationResponse {
		r := models.MedicationResponse{IsCompleted: true}
		if finished != "" {
			r.FinishedOn = &finished
		}
		if end != "" {
			r.EndDate = &end
		}
		return r
	}
	assert.True(t, medicationListLess(active("2026-01-01T08:00:00Z"), active("2026-01-02T08:00:00Z"), older, newer))
	assert.True(t, medicationListLess(active("2026-01-02T08:00:00Z"), active(""), older, newer))
	assert.True(t, medicationListLess(active(""), done("2026-01-01", ""), older, newer))
	assert.True(t, medicationListLess(done("2026-02-01", "2026-03-01"), done("", "2026-01-15"), older, newer))
	assert.True(t, medicationListLess(active(""), active(""), newer, older))
}
