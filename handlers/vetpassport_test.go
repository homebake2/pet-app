package handlers

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"myauthservice/models"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// timeParse парсит календарную дату "YYYY-MM-DD" для использования в
// AddRow(...) sqlmock — паника при ошибке приемлема в тестовом хелпере.
func timeParse(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// expectPetOwnedForCreate mocks database.GetPetIdDBByIDAndUserID (used by
// resolvePetForVetPassportCreate) reporting an existing, non-deleted pet
// owned by testUserID.
func expectPetOwnedForCreate(mock sqlmock.Sqlmock) {
	expectOwnedPets(mock, petRex)
}

func expectPetBelongsToUser(mock sqlmock.Sqlmock, belongs bool) {
	if belongs {
		expectPetRole(mock, "owner")
		return
	}
	expectPetRoleMissing(mock)
}

// ---------------------------------------------------------------------------
// Vaccination
// ---------------------------------------------------------------------------

const vaccinationsPath = "/pet/" + testPetID + "/vaccinations"

// expectVaccinationFactInsert — ожидание вставки факта на дату введения:
// факт создаётся при каждом создании прививки.
func expectVaccinationFactInsert(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`INSERT INTO event \(`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testAdministeredEventID))
	mock.ExpectExec(`INSERT INTO event_pet`).WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestCreateVaccinationHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectBegin()
	expectVaccinationFactInsert(mock)
	mock.ExpectQuery(`INSERT INTO vaccination`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("44444444-4444-4444-4444-444444444444"))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
		Name:             "Rabies",
		AdministeredDate: strPtr("2024-01-01"),
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusCreated, w.Code)
	var resp models.VaccinationCreatedResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "44444444-4444-4444-4444-444444444444", resp.ID)
	require.NotNil(t, resp.AdministeredEventID)
	assert.Equal(t, testAdministeredEventID, *resp.AdministeredEventID)
	assert.Nil(t, resp.ReminderPlanID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreateVaccinationHandler_ValidationError(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
		Name:             "",
		AdministeredDate: strPtr("2024-01-01"),
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// tz обязателен при создании и редактировании: без него 400, значения по
// умолчанию нет.
func TestCreateVaccinationHandler_MissingTimeZone(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath, models.CreateVaccinationRequest{
		Name:             "Rabies",
		AdministeredDate: strPtr("2024-01-01"),
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "VALIDATION_ERROR")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreateVaccinationHandler_PetNotOwned(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectOwnedPets(mock)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
		Name:             "Rabies",
		AdministeredDate: strPtr("2024-01-01"),
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPetVaccinationsHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetRole(mock, "owner")
	mock.ExpectQuery(`SELECT v\.id, v\.pet_id[\s\S]+FROM vaccination v`).
		WillReturnRows(newVaccinationRows().Rows)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodGet, vaccinationsPath, nil, true)
	GetPetVaccinationsHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusOK, w.Code)
	var resp models.VaccinationListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Empty(t, resp.Items)
	require.NoError(t, mock.ExpectationsWereMet())
}

var vaccinationSelect = `FROM vaccination v\s+WHERE v\.id = \$1 AND v\.deleted_at IS NULL`

var vaccinationColumns = []string{
	"id", "pet_id", "name", "scheduled_date", "administered_date", "administered_time",
	"previous_vaccination_id", "has_successor", "manufacturer", "batch_number", "batch_expires_on", "clinic", "veterinarian",
	"batch_id", "reminder_snapshot", "administered_event_id", "reminder_plan_id", "reminder_time", "repeat_interval_days", "deleted_at",
}

// shortVaccinationRows принимает строку сделанной прививки в сокращённом виде
// и дополняет её остальными столбцами значениями по умолчанию.
type shortVaccinationRows struct{ *sqlmock.Rows }

func newVaccinationRows() shortVaccinationRows {
	return shortVaccinationRows{sqlmock.NewRows(vaccinationColumns)}
}

func (s shortVaccinationRows) AddRow(id, petID, name, administeredDate, administeredTime, eventID, planID, deletedAt driver.Value) *sqlmock.Rows {
	var reminderTime driver.Value
	if planID != nil {
		reminderTime = "09:00"
	}
	return s.Rows.AddRow(id, petID, name, nil, administeredDate, administeredTime,
		nil, false, nil, nil, nil, nil, nil,
		nil, nil, eventID, planID, reminderTime, nil, deletedAt)
}

const (
	testVaccinationID       = "55555555-5555-5555-5555-555555555555"
	testAdministeredEventID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	testNextPlanID          = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

// Запрос настроек дополнительных напоминаний прививки
// (database.ListVaccinationExtraPlansWith): колонки reminderPlanColumns.
const vaccinationExtrasRe = `FROM reminder_plan p\s+WHERE p\.source = .vaccination_extra.`

var vaccinationExtraPlanColumns = []string{
	"id", "user_id", "source", "source_id", "type", "value", "notes", "frequency_type", "weekdays", "interval_days",
	"times", "start_date", "end_date", "tz", "created_at", "repeat_interval_days",
}

func vaccinationExtraPlanRow(planID, date, timeOfDay string) []driver.Value {
	return []driver.Value{
		planID, testUserID, "vaccination_extra", testVaccinationID, "vaccination", []byte(`{"name":"Rabies","vaccination_date":"2098-01-02"}`), nil, "once", nil, nil,
		"{" + timeOfDay + "}", timeParse(date), nil, "UTC", time.Now(), nil,
	}
}

// expectVaccinationExtras — ожидание чтения дополнительных напоминаний
// прививки с заданными строками (planID, date, time).
func expectVaccinationExtras(mock sqlmock.Sqlmock, rows ...[]driver.Value) {
	result := sqlmock.NewRows(vaccinationExtraPlanColumns)
	for _, row := range rows {
		result.AddRow(row...)
	}
	mock.ExpectQuery(vaccinationExtrasRe).WillReturnRows(result)
}

func TestUpdateVaccinationHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	expectPetBelongsToUser(mock, true)
	mock.ExpectBegin()
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	mock.ExpectExec(`UPDATE vaccination SET`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	newName := "Rabies v2"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID+"?tz=UTC", models.UpdateVaccinationRequest{Name: &newName}, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"administered_event_id":null,"reminder_plan_id":null,"next":null}`, w.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateVaccinationHandler_MissingTimeZone(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	expectPetBelongsToUser(mock, true)

	newName := "Rabies v2"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID, models.UpdateVaccinationRequest{Name: &newName}, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateVaccinationHandler_InvalidTimeZone(t *testing.T) {
	for _, tz := range []string{"Local", "Nowhere/City"} {
		t.Run(tz, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			mock.ExpectQuery(vaccinationSelect).
				WillReturnRows(newVaccinationRows().
					AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
			expectPetBelongsToUser(mock, true)

			name := "Rabies v2"
			w := httptest.NewRecorder()
			r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID+"?tz="+tz, models.UpdateVaccinationRequest{Name: &name}, true)
			VaccinationByIDHandler(w, r)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestUpdateVaccinationHandler_NotOwned(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	expectPetBelongsToUser(mock, false)

	newName := "Rabies v2"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID+"?tz=UTC", models.UpdateVaccinationRequest{Name: &newName}, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Факт на дату введения не может быть в будущем (правило факта): 400, ни
// прививка, ни факт не создаются (транзакция откатывается).
func TestCreateVaccinationHandler_FutureAdministeredFactRejected(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectBegin()
	mock.ExpectRollback()

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
		Name: "Rabies", AdministeredDate: strPtr("2098-01-01"),
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Напоминание на плановую дату должно быть строго в будущем: 400.
func TestCreateVaccinationHandler_PastReminderRejected(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO vaccination`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testVaccinationID))
	mock.ExpectRollback()

	addReminder := true
	scheduled := "2019-01-01"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
		Name: "Rabies", ScheduledDate: &scheduled, VaccinationReminders: models.VaccinationReminders{AddReminder: &addReminder},
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Запланированная прививка с add_reminder: создаются настройки напоминания
// (source=vaccination, разовое расписание) с одним напоминанием, их id
// записывается в прививку и возвращается как reminder_plan_id; факта нет.
func TestCreateVaccinationHandler_ReminderCreatesPlan(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO vaccination`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testVaccinationID))
	mock.ExpectExec(`INSERT INTO reminder_plan \(`).
		WithArgs(sqlmock.AnyArg(), uuid.MustParse(testUserID), "vaccination", uuid.MustParse(testVaccinationID), "vaccination",
			`{"name":"Rabies"}`, sqlmock.AnyArg(), "once", sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), "Europe/Moscow", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO reminder_plan_pet`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO reminder \(id, plan_id, remind_at, notes\)`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), remindAtsArray("2098-02-01T06:30:00Z"), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE vaccination SET reminder_plan_id = \$1 WHERE id = \$2`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	addReminder := true
	scheduled := "2098-02-01"
	reminderTime := "09:30"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=Europe/Moscow", models.CreateVaccinationRequest{
		Name: "Rabies", ScheduledDate: &scheduled,
		VaccinationReminders: models.VaccinationReminders{AddReminder: &addReminder, ReminderTime: &reminderTime},
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp models.VaccinationCreatedResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, testVaccinationID, resp.ID)
	assert.NotNil(t, resp.ReminderPlanID)
	assert.Nil(t, resp.AdministeredEventID)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Факт на дату введения создаётся в поясе клиента: 09:30 по Москве — 06:30Z.
func TestCreateVaccinationHandler_FactInClientTimeZone(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO event \(`).
		WithArgs(testUserID, mustRFC3339("2024-01-01T06:30:00Z"), "vaccination", sqlmock.AnyArg(), `{"name":"Rabies"}`, sqlmock.AnyArg(), true, uuid.NullUUID{}).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testAdministeredEventID))
	mock.ExpectExec(`INSERT INTO event_pet`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO vaccination`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testVaccinationID))
	mock.ExpectCommit()

	administeredTime := "09:30"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=Europe/Moscow", models.CreateVaccinationRequest{
		Name: "Rabies", AdministeredDate: strPtr("2024-01-01"), AdministeredTime: &administeredTime,
	}, true)
	CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"id":"`+testVaccinationID+`","administered_event_id":"`+testAdministeredEventID+`","reminder_plan_id":null,"next":null}`, w.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

// Удаление прививки в одной транзакции мягко удаляет её, связанный факт и
// жёстко — настройки напоминания.
func TestDeleteVaccinationHandler_DeletesLinkedRecords(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", testAdministeredEventID, testNextPlanID, nil))
	expectPetBelongsToUser(mock, true)
	mock.ExpectBegin()
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", testAdministeredEventID, testNextPlanID, nil))
	mock.ExpectExec(`UPDATE vaccination SET deleted_at`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE event SET deleted_at`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT id FROM reminder WHERE plan_id = ANY`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`DELETE FROM file WHERE owner_type = \$1 AND owner_id = ANY\(\$2\) RETURNING object_key`).
		WithArgs(reminderPlanFileOwnerType, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"object_key"}))
	mock.ExpectExec(`DELETE FROM reminder_plan WHERE id = ANY`).WillReturnResult(sqlmock.NewResult(0, 1))
	expectVaccinationExtras(mock)
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodDelete, "/vaccinations/"+testVaccinationID, nil, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDeleteVaccinationHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	expectPetBelongsToUser(mock, true)
	mock.ExpectBegin()
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "00:00", nil, nil, nil))
	mock.ExpectExec(`UPDATE vaccination SET deleted_at`).WillReturnResult(sqlmock.NewResult(0, 1))
	expectVaccinationExtras(mock)
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodDelete, "/vaccinations/"+testVaccinationID, nil, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func mustRFC3339(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// ---------------------------------------------------------------------------
// Allergy
// ---------------------------------------------------------------------------

func TestCreateAllergyHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnedForCreate(mock)
	mock.ExpectQuery(`INSERT INTO allergy`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("11111111-1111-1111-1111-111111111112"))

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, "/pet/"+testPetID+"/allergies", models.CreateAllergyRequest{
		Allergen: "Pollen",
		Severity: "mild",
	}, true)
	CreateAllergyHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusCreated, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreateAllergyHandler_InvalidSeverity(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPost, "/pet/"+testPetID+"/allergies", models.CreateAllergyRequest{
		Allergen: "Pollen",
		Severity: "not-a-severity",
	}, true)
	CreateAllergyHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDeleteAllergyHandler_NotOwned(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	allergyID := "22222222-2222-2222-2222-222222222223"
	mock.ExpectQuery(`SELECT id, pet_id, allergen, reaction, detected_date, severity, note, deleted_at\s+FROM allergy\s+WHERE id = \$1 AND deleted_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "pet_id", "allergen", "reaction", "detected_date", "severity", "note", "deleted_at"}).
			AddRow(allergyID, testPetID, "Pollen", nil, nil, "mild", nil, nil))
	expectPetBelongsToUser(mock, false)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodDelete, "/allergies/"+allergyID, nil, true)
	AllergyByIDHandler(w, r)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---------------------------------------------------------------------------
// Idempotency-Key создания сущностей ветпаспорта
// ---------------------------------------------------------------------------

const testIdempotencyKey = "6f1c2b9e-6c57-4c3b-9a55-0d6f6f1f2a10"

type vetPassportCreateCase struct {
	name  string
	table string
	path  string
	body  any
	// transactional — создание выполняется в транзакции: вместе с записью
	// создаются связанные записи.
	transactional bool
	handler       func(w http.ResponseWriter, r *http.Request, petID uuid.UUID)
}

func vetPassportCreateCases() []vetPassportCreateCase {
	return []vetPassportCreateCase{
		{"vaccination", "vaccination", "vaccinations?tz=UTC", models.CreateVaccinationRequest{Name: "Rabies", AdministeredDate: strPtr("2024-01-01")}, true, CreateVaccinationHandler},
		{"disease", "disease", "diseases", models.CreateDiseaseRequest{Name: "Otitis", DiagnosedDate: "2024-01-01", Status: "active"}, true, CreateDiseaseHandler},
		{"vet visit", "vet_visit", "vet-visits?tz=UTC", models.CreateVetVisitRequest{VisitDate: "2098-01-01", Reason: "Checkup"}, true, CreateVetVisitHandler},
		{"allergy", "allergy", "allergies", models.CreateAllergyRequest{Allergen: "Chicken", Severity: "mild"}, false, CreateAllergyHandler},
		{"medication", "medication", "medications?tz=UTC", models.CreateMedicationRequest{Name: "Drug", Dosage: "1 tab", AsNeeded: boolPtr(true)}, true, CreateMedicationHandler},
	}
}

func idempotentCreateRequest(t *testing.T, c vetPassportCreateCase) *http.Request {
	t.Helper()
	r := petRequest(t, http.MethodPost, "/pet/"+testPetID+"/"+c.path, c.body, true)
	r.Header.Set("Idempotency-Key", testIdempotencyKey)
	return r
}

func assertCreatedID(t *testing.T, w *httptest.ResponseRecorder, wantID string) {
	t.Helper()
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp models.IDResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, wantID, resp.ID)
}

// idempotencyLookup — запрос поиска записи по ключу; у прививки он учитывает и
// отметку запланированной (completion_key).
func idempotencyLookup(table string) string {
	if table == "vaccination" {
		return `SELECT id FROM vaccination WHERE pet_id = \$1 AND \(idempotency_key = \$2 OR completion_key = \$2\)`
	}
	return `SELECT id FROM ` + table + ` WHERE pet_id = \$1 AND idempotency_key = \$2`
}

// Первый запрос с ключом: записи ещё нет — вставка сохраняет ключ в строке.
func TestVetPassportCreate_IdempotencyKey_FirstRequestStoresKey(t *testing.T) {
	for _, c := range vetPassportCreateCases() {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			expectPetOwnedForCreate(mock)
			mock.ExpectQuery(idempotencyLookup(c.table)).
				WithArgs(uuid.MustParse(testPetID), testIdempotencyKey).
				WillReturnError(sql.ErrNoRows)
			if c.transactional {
				mock.ExpectBegin()
			}
			if c.table == "vaccination" {
				expectVaccinationFactInsert(mock)
			}
			mock.ExpectQuery(`INSERT INTO ` + c.table + ` \(.*idempotency_key, user_id\)`).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("44444444-4444-4444-4444-444444444444"))
			if c.table == "disease" {
				mock.ExpectExec(`INSERT INTO disease_state_change`).WillReturnResult(sqlmock.NewResult(0, 1))
			}
			if c.transactional {
				mock.ExpectCommit()
			}

			w := httptest.NewRecorder()
			c.handler(w, idempotentCreateRequest(t, c), uuid.MustParse(testPetID))

			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			var resp models.IDResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t, "44444444-4444-4444-4444-444444444444", resp.ID)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Повтор с тем же ключом (обрыв соединения после успешного создания):
// возвращается id ранее созданной записи, новая строка НЕ вставляется.
func TestVetPassportCreate_IdempotencyKey_ReplayReturnsExisting(t *testing.T) {
	for _, c := range vetPassportCreateCases() {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			expectPetOwnedForCreate(mock)
			mock.ExpectQuery(idempotencyLookup(c.table)).
				WithArgs(uuid.MustParse(testPetID), testIdempotencyKey).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("77777777-7777-7777-7777-777777777777"))

			w := httptest.NewRecorder()
			c.handler(w, idempotentCreateRequest(t, c), uuid.MustParse(testPetID))

			assertCreatedID(t, w, "77777777-7777-7777-7777-777777777777")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Гонка параллельных запросов с одним ключом: вставка падает на уникальном
// индексе — это не 500, а откат транзакции (проигравший не оставляет после
// себя ни фактов, ни напоминаний), повторный поиск и ответ ранее созданной
// записью.
func TestVetPassportCreate_IdempotencyKey_RaceReturnsExisting(t *testing.T) {
	for _, c := range vetPassportCreateCases() {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			expectPetOwnedForCreate(mock)
			lookup := idempotencyLookup(c.table)
			mock.ExpectQuery(lookup).WillReturnError(sql.ErrNoRows)
			if c.transactional {
				mock.ExpectBegin()
			}
			if c.table == "vaccination" {
				expectVaccinationFactInsert(mock)
			}
			mock.ExpectQuery(`INSERT INTO ` + c.table).WillReturnError(&pq.Error{Code: "23505"})
			if c.transactional {
				mock.ExpectRollback()
			}
			mock.ExpectQuery(lookup).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("77777777-7777-7777-7777-777777777777"))

			w := httptest.NewRecorder()
			c.handler(w, idempotentCreateRequest(t, c), uuid.MustParse(testPetID))

			assertCreatedID(t, w, "77777777-7777-7777-7777-777777777777")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestVetPassportCreate_IdempotencyKey_Invalid(t *testing.T) {
	for _, c := range vetPassportCreateCases() {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)

			w := httptest.NewRecorder()
			r := idempotentCreateRequest(t, c)
			r.Header.Set("Idempotency-Key", "not-a-uuid")
			c.handler(w, r, uuid.MustParse(testPetID))

			assert.Equal(t, http.StatusBadRequest, w.Code)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// GET списка отдаёт хранимое administered_time (HH:MM) каждой прививки.
func TestGetPetVaccinationsHandler_ReturnsAdministeredTime(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetRole(mock, "owner")
	mock.ExpectQuery(`FROM vaccination v\s+WHERE v\.pet_id = \$1 AND v\.deleted_at IS NULL`).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "09:30", nil, nil, nil))
	mock.ExpectQuery(`SELECT owner_id, COUNT\(\*\) FROM file`).
		WillReturnRows(sqlmock.NewRows([]string{"owner_id", "count"}))
	mock.ExpectQuery(`FROM reminder_plan p\s+WHERE p\.source = .vaccination_extra.`).
		WillReturnRows(sqlmock.NewRows(vaccinationExtraPlanColumns))
	expectVetPassportAuthors(mock, testVaccinationID)

	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodGet, vaccinationsPath, nil, true)
	GetPetVaccinationsHandler(w, r, uuid.MustParse(testPetID))

	assert.Equal(t, http.StatusOK, w.Code)
	var resp models.VaccinationListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Items, 1)
	require.NotNil(t, resp.Items[0].AdministeredTime)
	assert.Equal(t, "09:30", *resp.Items[0].AdministeredTime)
	require.NoError(t, mock.ExpectationsWereMet())
}

// POST сохраняет administered_time в прививке как HH:MM (секунды
// отбрасываются); не переданное — NULL (время не указано).
func TestCreateVaccinationHandler_StoresAdministeredTime(t *testing.T) {
	cases := []struct {
		name     string
		input    *string
		expected any
	}{
		{"with seconds", strPtr("09:30:45"), "09:30"},
		{"omitted", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			expectPetOwnedForCreate(mock)
			mock.ExpectBegin()
			expectVaccinationFactInsert(mock)
			mock.ExpectQuery(`INSERT INTO vaccination`).
				WithArgs(testPetID, "Rabies", sqlmock.AnyArg(), sqlmock.AnyArg(), c.expected, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), testUserID).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(testVaccinationID))
			mock.ExpectCommit()

			w := httptest.NewRecorder()
			r := petRequest(t, http.MethodPost, vaccinationsPath+"?tz=UTC", models.CreateVaccinationRequest{
				Name: "Rabies", AdministeredDate: strPtr("2024-01-01"), AdministeredTime: c.input,
			}, true)
			CreateVaccinationHandler(w, r, uuid.MustParse(testPetID))

			assert.Equal(t, http.StatusCreated, w.Code)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// PATCH с administered_time обновляет поле вакцинации, даже когда связанного
// факта нет (он создаётся заново).
func TestUpdateVaccinationHandler_AdministeredTimeUpdatesField(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "08:00", nil, nil, nil))
	expectPetBelongsToUser(mock, true)
	mock.ExpectBegin()
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "08:00", nil, nil, nil))
	expectVaccinationFactInsert(mock)
	mock.ExpectExec(`UPDATE vaccination SET administered_time = \$1, administered_event_id = \$2 WHERE id = \$3`).
		WithArgs("09:30", sqlmock.AnyArg(), testVaccinationID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	adminTime := "09:30:00"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID+"?tz=UTC", models.UpdateVaccinationRequest{AdministeredTime: &adminTime}, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// PATCH без administered_time оставляет сохранённое значение: поле в UPDATE
// не входит.
func TestUpdateVaccinationHandler_AdministeredTimeKeptWhenOmitted(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "08:00", nil, nil, nil))
	expectPetBelongsToUser(mock, true)
	mock.ExpectBegin()
	mock.ExpectQuery(vaccinationSelect).
		WillReturnRows(newVaccinationRows().
			AddRow(testVaccinationID, testPetID, "Rabies", timeParse("2024-01-01"), "08:00", nil, nil, nil))
	mock.ExpectExec(`UPDATE vaccination SET name = \$1 WHERE id = \$2`).
		WithArgs("Rabies v2", testVaccinationID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	newName := "Rabies v2"
	w := httptest.NewRecorder()
	r := petRequest(t, http.MethodPatch, "/vaccinations/"+testVaccinationID+"?tz=UTC", models.UpdateVaccinationRequest{Name: &newName}, true)
	VaccinationByIDHandler(w, r)

	assert.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}
