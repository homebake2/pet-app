package handlers

import (
	"encoding/json"
	"myauthservice/models"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Системный тип события vaccination: запреты POST/PATCH, поддержка
// value.vaccination_at у дополнительных напоминаний, импорт.

func TestCreateEventHandler_VaccinationTypeRejected(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)

	w := postEvent(t, createBody([]string{testPetID}, "vaccination", `{"name":"Rabies"}`))

	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

// У события типа vaccination type и value через PATCH не меняются.
func TestUpdateEventHandler_VaccinationTypeAndValueImmutable(t *testing.T) {
	newType := "other"
	cases := []struct {
		name string
		req  models.UpdateEventRequest
	}{
		{"value", models.UpdateEventRequest{Value: eventValuePtr(`{"name":"Other"}`)}},
		{"type и value", models.UpdateEventRequest{Type: &newType, Value: eventValuePtr(`{"label":"x"}`)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			expectEventForUserWritable(mock, testEventID, "vaccination", `{"name":"Rabies"}`, petRex)

			w := patchEvent(t, c.req)

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Дата и заметка факта вакцинации редактируются как у обычного события.
func TestUpdateEventHandler_VaccinationNotesEditable(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectEventForUserWritable(mock, testEventID, "vaccination", `{"name":"Rabies"}`, petRex)
	mock.ExpectBegin()
	expectEventForUserWritable(mock, testEventID, "vaccination", `{"name":"Rabies"}`, petRex)
	mock.ExpectExec(`UPDATE event SET`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	notes := "заметка"
	w := patchEvent(t, models.UpdateEventRequest{Notes: &notes})

	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

// Другую запись нельзя перевести в тип vaccination.
func TestUpdateEventHandler_ChangeTypeToVaccinationRejected(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectEventForUserWritable(mock, testEventID, "other", `{"label":"x"}`, petRex)

	newType := "vaccination"
	w := patchEvent(t, models.UpdateEventRequest{Type: &newType, Value: eventValuePtr(`{"name":"Rabies"}`)})

	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}

// Импорт проверяет форму value типа vaccination по реестру.
func TestImportLocalDataHandler_InvalidVaccinationValueRejected(t *testing.T) {
	cases := map[string]string{
		"нет name":                 `{}`,
		"пустое name":              `{"name":""}`,
		"vaccination_at":           `{"name":"Rabies","vaccination_at":"2098-01-02T10:00:00Z"}`,
		"vaccination_date не дата": `{"name":"Rabies","vaccination_date":"2098-01-02T10:00:00Z"}`,
		"лишнее поле label":        `{"name":"Rabies","label":"x"}`,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			mock := setupMockDB(t)
			expectTokensValid(mock, testUserID)
			mock.ExpectExec(`INSERT INTO import_local_data_idempotency_key`).
				WithArgs(testUserID, testImportIdempotencyKey).
				WillReturnResult(sqlmock.NewResult(0, 1))

			w := httptest.NewRecorder()
			r := importRequest(t, models.ImportLocalDataRequest{
				ReminderPlans: []models.ImportReminderPlan{},
				Pets:          []models.ImportLocalDataPet{validImportPet("local-1")},
				Events: []models.ImportLocalDataEvent{{
					LocalID: "event-1", PetLocalIDs: []string{"local-1"}, Date: "2024-01-01T12:00:00Z",
					Type: "vaccination", Value: eventValue(value),
				}},
			}, true, testImportIdempotencyKey)
			ImportLocalDataHandler(w, r)

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Факт, создаваемый отметкой «выполнено» дополнительного напоминания, не
// несёт vaccination_date.
func TestFactValueFromPlanValue(t *testing.T) {
	got, err := factValueFromPlanValue("vaccination", json.RawMessage(`{"name":"Rabies","vaccination_date":"2098-01-02"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"Rabies"}`, string(got))

	got, err = factValueFromPlanValue("other", json.RawMessage(`{"label":"x"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"label":"x"}`, string(got))
}
