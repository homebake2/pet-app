//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"myauthservice/database"

	"github.com/stretchr/testify/require"
)

// fullVetpassport заводит питомцу связанные болезнь, запланированный визит с
// напоминанием, состоявшийся визит и лекарство с набором и фактом приёма.
type fullVetpassportRecords struct {
	disease, planned, past, medication, intake, purchase string
}

func fullVetpassport(t *testing.T, token, petID string) fullVetpassportRecords {
	t.Helper()
	var r fullVetpassportRecords
	r.disease = createRecord(t, token, "/pet/"+petID+"/diseases", map[string]any{"name": "Отит", "diagnosed_date": "2024-01-01", "status": "active"})
	r.past = createVisit(t, token, petID, map[string]any{"visit_date": "2024-02-01", "reason": "Уши", "disease_ids": []string{r.disease}})
	r.planned = createVisit(t, token, petID, map[string]any{
		"visit_date": futureDate(7), "reason": "Контроль", "disease_ids": []string{r.disease},
		"reminders": []any{reminderAt(futureDate(6), "09:00")},
	})
	body := medicationRequest(futureDate(1), "", "08:00")
	body["add_reminders"] = true
	body["disease_ids"] = []string{r.disease}
	body["vet_visit_id"] = r.past
	r.medication = createMedication(t, token, petID, body)
	r.intake = createRecord(t, token, "/events", map[string]any{
		"pet_ids": []string{petID}, "date": "2024-02-02T08:00:00Z", "type": "medication",
		"value": map[string]any{"name": "Amoxicillin"}, "medication_id": r.medication,
	})
	return r
}

// Передача питомца: записи и связи переходят вместе с ним, напоминания
// удаляются и отключаются; общая покупка копируется получателю со связью, а у
// отправителя связь с ушедшим лекарством снимается.
func TestVetpassport_PetTransfer(t *testing.T) {
	resetDB(t)
	sender := newTransferUser(t, "Отправитель")
	receiver := newTransferUser(t, "Получатель")
	cat := createPet(t, sender.token, "Барсик")
	dog := createPet(t, sender.token, "Рекс")
	records := fullVetpassport(t, sender.token, cat)
	purchase := createRecord(t, sender.token, "/events", map[string]any{
		"pet_ids": []string{dog, cat}, "date": "2024-02-02T08:00:00Z", "type": "purchase",
		"value": map[string]any{"category": "medicines", "price": 100}, "medication_id": records.medication,
	})
	visitEvent := *getVisit(t, sender.token, records.past).EventID

	transfer := createTransfer(t, sender.token, cat)
	accept := postTransferCode(t, "accept", receiver.token, transfer.Code)
	require.Equalf(t, http.StatusOK, accept.status, "%s", accept.body)

	visit := getVisit(t, receiver.token, records.past)
	require.Equal(t, visitEvent, *visit.EventID)
	require.Equal(t, []string{records.disease}, visit.DiseaseIDs)
	require.Empty(t, getVisit(t, receiver.token, records.planned).Reminders)
	medication := getMedication(t, receiver.token, records.medication)
	require.Nil(t, medication.ReminderPlanID)
	require.False(t, medication.Reminders.Enabled)
	require.Equal(t, records.past, *medication.VetVisitID)
	require.Equal(t, records.medication, *getEvent(t, receiver.token, records.intake).MedicationID)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	require.Nil(t, getEvent(t, sender.token, purchase).MedicationID, "лекарство ушло к получателю")
	require.Equal(t, 1, countRows(t, `
		SELECT COUNT(*) FROM event e JOIN event_pet ep ON ep.event_id = e.id
		WHERE e.type = 'purchase' AND e.user_id = $1 AND ep.pet_id = $2 AND e.medication_id = $3`,
		receiver.id, cat, records.medication), "копия покупки у получателя сохраняет связь")
}

func TestVetpassport_PetDeleteAccountDeleteAndRetention(t *testing.T) {
	resetDB(t)
	owner := newTransferUser(t, "Владелец")
	cat := createPet(t, owner.token, "Барсик")
	records := fullVetpassport(t, owner.token, cat)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/pet/"+cat, nil, owner.token)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM medication WHERE id = $1 AND NOT reminders_enabled AND reminder_plan_id IS NULL`, records.medication))

	// Retention: физическое удаление записей Ветпаспорта по сроку не ломается
	// связями.
	old := time.Now().Add(-database.SoftDeletedRetention - time.Hour)
	other := createPet(t, owner.token, "Мурка")
	second := fullVetpassport(t, owner.token, other)
	for _, table := range []string{"disease", "vet_visit", "medication"} {
		_, err := database.DB.Exec(`UPDATE `+table+` SET deleted_at = $1 WHERE pet_id = $2`, old, other)
		require.NoError(t, err)
	}
	_, err := database.PurgeSoftDeleted(database.SoftDeletedRetention)
	require.NoError(t, err)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM disease WHERE pet_id = $1`, other))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM medication WHERE pet_id = $1`, other))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM disease_state_change h JOIN disease d ON d.id = h.disease_id WHERE d.pet_id = $1`, other))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE id = $1 AND medication_id IS NULL`, second.intake))

	// Удаление аккаунта убирает все записи, включая новые таблицы.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/profile", nil, owner.token)
	for _, table := range []string{"disease", "disease_state_change", "vet_visit", "vet_visit_disease", "medication", "medication_disease", "event", "reminder_plan"} {
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM `+table), table)
	}
}

// Файлы всех неудалённых записей Ветпаспорта: по дате записи убыв., без даты в
// конце; доступ — любая роль.
func TestVetpassport_Files(t *testing.T) {
	resetDB(t)
	owner := newTransferUser(t, "Владелец")
	viewer := newAccessUser(t, "Гость")
	stranger := newTransferUser(t, "Чужой")
	cat := createPet(t, owner.token, "Барсик")
	path := "/pet/" + cat + "/vetpassport/files"

	empty := expectStatus(t, http.StatusOK, http.MethodGet, path, nil, owner.token)
	require.JSONEq(t, `{"items":[]}`, string(empty.body))

	disease := createRecord(t, owner.token, "/pet/"+cat+"/diseases", map[string]any{"name": "Отит", "diagnosed_date": "2024-02-01", "status": "active"})
	visit := createVisit(t, owner.token, cat, map[string]any{"visit_date": "2024-03-01", "reason": "Осмотр"})
	vaccination := createRecord(t, owner.token, "/pet/"+cat+"/vaccinations?tz=UTC", map[string]any{"name": "Rabies", "administered_date": "2024-01-01"})
	allergy := createRecord(t, owner.token, "/pet/"+cat+"/allergies", map[string]any{"allergen": "Курица", "severity": "mild"})
	medication := createMedication(t, owner.token, cat, medicationRequest("2024-04-01", "", "08:00"))
	deleted := createRecord(t, owner.token, "/pet/"+cat+"/diseases", map[string]any{"name": "Удалённая", "diagnosed_date": "2024-05-01", "status": "active"})

	uploadAndConfirmFile(t, owner.token, "disease_file", disease, "image/png")
	firstVisitFile := uploadAndConfirmFile(t, owner.token, "vet_visit_file", visit, "application/pdf")
	secondVisitFile := uploadAndConfirmFile(t, owner.token, "vet_visit_file", visit, "image/jpeg")
	uploadAndConfirmFile(t, owner.token, "vaccination_file", vaccination, "image/png")
	uploadAndConfirmFile(t, owner.token, "allergy_file", allergy, "image/png")
	uploadAndConfirmFile(t, owner.token, "medication_file", medication, "image/png")
	uploadAndConfirmFile(t, owner.token, "disease_file", deleted, "image/png")
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/diseases/"+deleted, nil, owner.token)

	grantAccess(t, owner, viewer, cat, "view")
	resp := expectStatus(t, http.StatusOK, http.MethodGet, path, nil, viewer.token)
	var body struct {
		Items []struct {
			FileID      string  `json:"file_id"`
			RecordType  string  `json:"record_type"`
			RecordID    string  `json:"record_id"`
			RecordTitle string  `json:"record_title"`
			RecordDate  *string `json:"record_date"`
		} `json:"items"`
	}
	resp.decode(t, &body)
	var got []string
	for _, item := range body.Items {
		date := "-"
		if item.RecordDate != nil {
			date = *item.RecordDate
		}
		got = append(got, item.RecordType+" "+item.RecordTitle+" "+date)
	}
	require.Equal(t, []string{
		"medication Amoxicillin 2024-04-01",
		"vet_visit Осмотр 2024-03-01",
		"vet_visit Осмотр 2024-03-01",
		"disease Отит 2024-02-01",
		"vaccination Rabies 2024-01-01",
		"allergy Курица -",
	}, got)
	require.Equal(t, firstVisitFile, body.Items[1].FileID)
	require.Equal(t, secondVisitFile, body.Items[2].FileID)

	expectStatus(t, http.StatusNotFound, http.MethodGet, path, nil, stranger.token)
}

// view читает записи Ветпаспорта, но не меняет их.
func TestVetpassport_ViewRoleCannotWrite(t *testing.T) {
	resetDB(t)
	owner := newTransferUser(t, "Владелец")
	viewer := newAccessUser(t, "Гость")
	stranger := newTransferUser(t, "Чужой")
	cat := createPet(t, owner.token, "Барсик")
	records := fullVetpassport(t, owner.token, cat)
	grantAccess(t, owner, viewer, cat, "view")

	getMedication(t, viewer.token, records.medication)
	getVisit(t, viewer.token, records.planned)

	writes := []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/medications/" + records.medication + "/finish?tz=UTC", map[string]any{"date": futureDate(0)}},
		{http.MethodPost, "/medications/" + records.medication + "/resume?tz=UTC", nil},
		{http.MethodPost, "/medications/" + records.medication + "/reminders?tz=UTC", nil},
		{http.MethodPatch, "/medications/" + records.medication + "?tz=UTC", map[string]any{"note": "x"}},
		{http.MethodPost, "/vet-visits/" + records.planned + "/complete?tz=UTC", nil},
		{http.MethodPatch, "/vet-visits/" + records.planned + "?tz=UTC", map[string]any{"reason": "x"}},
		{http.MethodPatch, "/diseases/" + records.disease, map[string]any{"name": "x"}},
	}
	for _, w := range writes {
		expectStatus(t, http.StatusForbidden, w.method, w.path, w.body, viewer.token)
		expectStatus(t, http.StatusNotFound, w.method, w.path, w.body, stranger.token)
	}
}
