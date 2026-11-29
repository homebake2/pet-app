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
	scheduled := "2098-01-02"
	valid := models.VaccinationExtraReminderRequest{Date: "2098-01-01", Time: "08:00"}
	six := make([]models.VaccinationExtraReminderRequest, 6)
	for i := range six {
		six[i] = models.VaccinationExtraReminderRequest{Date: "2098-01-01", Time: "0" + string(rune('1'+i)) + ":00"}
	}
	planID := testExtraPlanID1
	planned := func(extras ...models.VaccinationExtraReminderRequest) models.CreateVaccinationRequest {
		return models.CreateVaccinationRequest{
			Name: "Rabies", ScheduledDate: &scheduled,
			VaccinationReminders: models.VaccinationReminders{ExtraReminders: extras},
		}
	}
	doneWithoutNext := planned(valid)
	doneWithoutNext.ScheduledDate, doneWithoutNext.AdministeredDate = nil, strPtr("2024-01-01")
	cases := map[string]models.CreateVaccinationRequest{
		"сделанная без next_date": doneWithoutNext,
		"более пяти":              planned(six...),
		"некорректная дата":       planned(models.VaccinationExtraReminderRequest{Date: "01.01.2098", Time: "08:00"}),
		"некорректное время":      planned(models.VaccinationExtraReminderRequest{Date: "2098-01-01", Time: "8am"}),
		"plan_id при создании":    planned(models.VaccinationExtraReminderRequest{PlanID: &planID, Date: "2098-01-01", Time: "08:00"}),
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

// Импорт: состояние прививки, связи и extra_reminder_plan_local_ids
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
			LocalID: "vac-1", PetLocalID: "local-1", Name: "Бешенство", ScheduledDate: strPtr("2024-02-01"),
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
		{"без дат", nil, mutate(func(v *models.ImportVaccination) { v.ScheduledDate = nil })},
		{"сведения у запланированной", nil, mutate(func(v *models.ImportVaccination) {
			v.Manufacturer = strPtr("Nobivac")
		})},
		{"manufacturer длиннее 100", nil, mutate(func(v *models.ImportVaccination) {
			v.AdministeredDate = strPtr("2024-01-01")
			v.Manufacturer = strPtr(strings.Repeat("x", 101))
		})},
		{"previous на себя", nil, mutate(func(v *models.ImportVaccination) { v.PreviousVaccinationLocalID = strPtr("vac-1") })},
		{"previous не найден", nil, mutate(func(v *models.ImportVaccination) { v.PreviousVaccinationLocalID = strPtr("nope") })},
		{"напоминания у сделанной", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.AdministeredDate, v.ExtraReminderPlanLocalIDs = strPtr("2024-01-01"), []string{"p1"}
		})},
		{"extra более пяти", nil, mutate(func(v *models.ImportVaccination) {
			v.ExtraReminderPlanLocalIDs = []string{"a", "b", "c", "d", "e", "f"}
		})},
		{"extra повторяются", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.ExtraReminderPlanLocalIDs = []string{"p1", "p1"}
		})},
		{"extra включает reminder_plan_local_id", []models.ImportReminderPlan{oncePlan("p1")}, mutate(func(v *models.ImportVaccination) {
			v.ReminderPlanLocalID, v.ExtraReminderPlanLocalIDs = strPtr("p1"), []string{"p1"}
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
