package handlers

import (
	"myauthservice/models"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Дополнительные напоминания вакцинации, повтор, связи — см. «Вакцинации — Backend».

const (
	testExtraPlanID1 = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	testExtraPlanID2 = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

// Невалидные дополнительные напоминания отклоняются до обращения к БД.
func TestCreateVaccinationHandler_ExtraRemindersInvalid(t *testing.T) {
	nextDate := "2098-01-02"
	valid := models.VaccinationExtraReminderRequest{Date: "2098-01-01", Time: "08:00"}
	six := make([]models.VaccinationExtraReminderRequest, 6)
	for i := range six {
		six[i] = models.VaccinationExtraReminderRequest{Date: "2098-01-01", Time: "0" + string(rune('1'+i)) + ":00"}
	}
	planID := testExtraPlanID1
	cases := map[string]models.CreateVaccinationRequest{
		"без next_date": {
			Name: "Rabies", AdministeredDate: "2024-01-01",
			ExtraReminders: []models.VaccinationExtraReminderRequest{valid},
		},
		"более пяти": {
			Name: "Rabies", AdministeredDate: "2024-01-01", NextDate: &nextDate, ExtraReminders: six,
		},
		"некорректная дата": {
			Name: "Rabies", AdministeredDate: "2024-01-01", NextDate: &nextDate,
			ExtraReminders: []models.VaccinationExtraReminderRequest{{Date: "01.01.2098", Time: "08:00"}},
		},
		"некорректное время": {
			Name: "Rabies", AdministeredDate: "2024-01-01", NextDate: &nextDate,
			ExtraReminders: []models.VaccinationExtraReminderRequest{{Date: "2098-01-01", Time: "8am"}},
		},
		"plan_id при создании": {
			Name: "Rabies", AdministeredDate: "2024-01-01", NextDate: &nextDate,
			ExtraReminders: []models.VaccinationExtraReminderRequest{{PlanID: &planID, Date: "2098-01-01", Time: "08:00"}},
		},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)

			w := httptest.NewRecorder()
			CreateVaccinationHandler(w, petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", req, true), uuid.MustParse(testPetID))

			assert.Equal(t, http.StatusBadRequest, w.Code)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Импорт: completed_on, связи, повтор и extra_reminder_plan_local_ids
// валидируются до обращения к БД.
func TestImportLocalDataHandler_VaccinationExtrasRejected(t *testing.T) {
	oncePlan := func(localID string) models.ImportReminderPlan {
		plan := validImportReminderPlan(localID, "local-1")
		plan.FrequencyType = "once"
		plan.Type = "vaccination"
		plan.Value = eventValue(`{"name":"Прививка"}`)
		return plan
	}
	base := func() models.ImportVaccination {
		return models.ImportVaccination{
			LocalID: "vac-1", PetLocalID: "local-1", Name: "Бешенство", AdministeredDate: "2024-01-01",
			NextDate: strPtr("2024-02-01"),
		}
	}
	mutate := func(f func(v *models.ImportVaccination)) models.ImportVaccination {
		v := base()
		f(&v)
		return v
	}
	cases := []struct {
		name string
		plan []models.ImportReminderPlan
		vac  models.ImportVaccination
	}{
		{"completed_on без completed_at", nil, mutate(func(v *models.ImportVaccination) {
			v.NextDate, v.CompletedOn = nil, strPtr("2024-03-01")
		})},
		{"некорректный completed_on", nil, mutate(func(v *models.ImportVaccination) {
			v.NextDate, v.CompletedAt, v.CompletedOn = nil, strPtr("2024-03-01T08:00:00Z"), strPtr("01.03.2024")
		})},
		{"manufacturer длиннее 100", nil, mutate(func(v *models.ImportVaccination) {
			v.Manufacturer = strPtr(strings.Repeat("x", 101))
		})},
		{"previous на себя", nil, mutate(func(v *models.ImportVaccination) { v.PreviousVaccinationLocalID = strPtr("vac-1") })},
		{"previous не найден", nil, mutate(func(v *models.ImportVaccination) { v.PreviousVaccinationLocalID = strPtr("nope") })},
		{"completed_at вместе с next_date", nil, mutate(func(v *models.ImportVaccination) {
			v.CompletedAt = strPtr("2024-03-01T08:00:00Z")
		})},
		{"extra без next_date", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.NextDate, v.ExtraReminderPlanLocalIDs = nil, []string{"p1"}
		})},
		{"extra более пяти", nil, mutate(func(v *models.ImportVaccination) {
			v.ExtraReminderPlanLocalIDs = []string{"a", "b", "c", "d", "e", "f"}
		})},
		{"extra повторяются", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.ExtraReminderPlanLocalIDs = []string{"p1", "p1"}
		})},
		{"extra включает next_reminder_plan_local_id", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.NextReminderPlanLocalID, v.ExtraReminderPlanLocalIDs = strPtr("p1"), []string{"p1"}
		})},
		{"extra не найден в reminder_plans", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.ExtraReminderPlanLocalIDs = []string{"nope"}
		})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			mock.ExpectExec(`INSERT INTO import_local_data_idempotency_key`).
				WithArgs(testUserID, testImportIdempotencyKey).
				WillReturnResult(sqlmock.NewResult(0, 1))

			plans := c.plan
			if plans == nil {
				plans = []models.ImportReminderPlan{}
			}
			w := httptest.NewRecorder()
			ImportLocalDataHandler(w, importRequest(t, models.ImportLocalDataRequest{
				Pets:          []models.ImportLocalDataPet{validImportPet("local-1")},
				Events:        []models.ImportLocalDataEvent{},
				ReminderPlans: plans,
				Vaccinations:  []models.ImportVaccination{c.vac},
			}, true, testImportIdempotencyKey))

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
