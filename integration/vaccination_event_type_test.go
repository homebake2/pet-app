//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Системный тип события vaccination: факт и напоминания несут type=vaccination
// и value={name[, vaccination_date]}.

func assertExtrasVaccinationDate(t *testing.T, token string, item vaccinationItemBody, name, date string) {
	t.Helper()
	require.NotEmpty(t, item.ExtraReminders)
	for _, extra := range item.ExtraReminders {
		plan := getReminderPlan(t, token, extra.PlanID)
		require.Equal(t, "vaccination", plan.Type)
		require.Equal(t, name, plan.Value.Name)
		require.Equal(t, date, plan.Value.VaccinationDate)
	}
}

func createDoneVaccination(t *testing.T, token, petID string) string {
	t.Helper()
	return createVaccinationReturningID(t, token, petID, map[string]any{"name": "Rabies", "administered_date": "2024-01-01"})
}

// У факта и основного напоминания нет vaccination_date, у дополнительных она
// равна плановой дате.
func TestVaccinationType_CreateWritesTypedRecords(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	_, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	createDoneVaccination(t, tokens.AccessToken, petID)

	events := listPetEvents(t, tokens.AccessToken, petID)
	require.Len(t, events, 1)
	require.Equal(t, "vaccination", events[0].Type)
	require.Equal(t, "Rabies", events[0].Value.Name)
	require.Empty(t, events[0].Value.VaccinationDate)

	main := getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID)
	require.Equal(t, "vaccination", main.Type)
	require.Empty(t, main.Value.VaccinationDate)

	assertExtrasVaccinationDate(t, tokens.AccessToken, item, "Rabies", futureDate(30))
}

// vaccination_date — календарная плановая дата и не зависит от пояса запроса.
func TestVaccinationType_VaccinationDateIndependentOfTimeZone(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	resp := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=Pacific/Auckland", plannedRequest(map[string]any{
		"reminder_time": "01:00", "add_reminder": true,
		"extra_reminders": []map[string]any{extraReminder(futureDate(10), "08:00")},
	}), tokens.AccessToken)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)

	items := listVaccinations(t, tokens.AccessToken, petID)
	assertExtrasVaccinationDate(t, tokens.AccessToken, items[0], "Rabies", futureDate(30))
}

// Смена name обновляет value.name напоминаний и факта; смена плановой даты
// пересчитывает vaccination_date, не трогая расписание дополнительных.
func TestVaccinationType_PatchSyncsNameAndVaccinationDate(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	path := "/vaccinations/" + id + "?tz=UTC"

	rename := doRequest(t, http.MethodPatch, path, map[string]any{"name": "Rabies 2"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, rename.status, "%s", rename.body)
	require.Equal(t, "Rabies 2", getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID).Value.Name)
	assertExtrasVaccinationDate(t, tokens.AccessToken, getVaccination(t, tokens.AccessToken, id), "Rabies 2", futureDate(30))

	move := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(40), "reminder_time": "11:30"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, move.status, "%s", move.body)
	updated := getVaccination(t, tokens.AccessToken, id)
	assertExtrasVaccinationDate(t, tokens.AccessToken, updated, "Rabies 2", futureDate(40))
	require.Equal(t, futureDate(10), updated.ExtraReminders[0].Date)

	done := createDoneVaccination(t, tokens.AccessToken, petID)
	renameDone := doRequest(t, http.MethodPatch, "/vaccinations/"+done+"?tz=UTC", map[string]any{"name": "Plague"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, renameDone.status, "%s", renameDone.body)
	require.Equal(t, "Plague", listPetEvents(t, tokens.AccessToken, petID)[0].Value.Name)
}

// Перенос основного напоминания из календаря пересчитывает vaccination_date.
func TestVaccinationType_CalendarMoveSyncsVaccinationDate(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)

	move := doRequest(t, http.MethodPatch, "/reminder-plans/"+*item.ReminderPlanID+"?tz=UTC", map[string]any{
		"frequency_type": "once", "times": []string{"16:20"}, "start_date": futureDate(45),
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, move.status, "%s", move.body)

	updated := getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, futureDate(45), *updated.ScheduledDate)
	assertExtrasVaccinationDate(t, tokens.AccessToken, updated, "Rabies", futureDate(45))
	require.Equal(t, futureDate(10), updated.ExtraReminders[0].Date)
}

// POST /events и POST /reminder-plans с type=vaccination — 400; type/value
// записи через PATCH не меняются.
func TestVaccinationType_Prohibitions(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	_, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	createDoneVaccination(t, tokens.AccessToken, petID)

	postEvent := doRequest(t, http.MethodPost, "/events", map[string]any{
		"pet_ids": []string{petID}, "date": "2024-01-01T08:00:00Z", "type": "vaccination",
		"value": map[string]any{"name": "Rabies"},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, postEvent.status, "%s", postEvent.body)

	postPlan := postReminderPlan(t, tokens.AccessToken, map[string]any{
		"id": uuid.NewString(), "pet_ids": []string{petID}, "type": "vaccination",
		"value": map[string]any{"name": "Rabies"}, "frequency_type": "once",
		"times": []string{"10:00"}, "start_date": futureDate(5),
	}, "UTC")
	require.Equalf(t, http.StatusBadRequest, postPlan.status, "%s", postPlan.body)

	eventID := listPetEvents(t, tokens.AccessToken, petID)[0].ID
	for name, body := range map[string]map[string]any{
		"value":      {"value": map[string]any{"name": "Другое"}},
		"type+value": {"type": "other", "value": map[string]any{"label": "x"}},
	} {
		resp := doRequest(t, http.MethodPatch, "/events/"+eventID, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
		extraPath := "/reminder-plans/" + item.ExtraReminders[0].PlanID + "?tz=UTC"
		resp = doRequest(t, http.MethodPatch, extraPath, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
	other := createEventReturningID(t, tokens.AccessToken, petID, "2024-01-01T08:00:00Z", "other", map[string]any{"label": "x"})
	toVaccination := doRequest(t, http.MethodPatch, "/events/"+other, map[string]any{
		"type": "vaccination", "value": map[string]any{"name": "Rabies"},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, toVaccination.status, "%s", toVaccination.body)
	editable := doRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{
		"date": "2024-01-05T00:00:00Z", "notes": "заметка",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, editable.status, "%s", editable.body)
}

func TestVaccinationType_EventsSearchByName(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	createDoneVaccination(t, tokens.AccessToken, petID)
	createEventReturningID(t, tokens.AccessToken, petID, "2024-01-02T08:00:00Z", "other", map[string]any{"label": "хромота"})

	resp := doRequest(t, http.MethodGet, "/pet/"+petID+"/events?search=rabi", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []petEventItem `json:"items"`
		Total int            `json:"total"`
	}
	resp.decode(t, &body)
	require.Equal(t, 1, body.Total)
	require.Equal(t, "vaccination", body.Items[0].Type)
}

func TestVaccinationType_NotInStats(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	createDoneVaccination(t, tokens.AccessToken, petID)

	resp := doUnvalidatedRequest(t, http.MethodGet, "/events/stats?pet_id="+petID+"&types=vaccination&from=2024-01-01&to=2024-12-31&interval=month&tz=UTC", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)
}

// Импорт принимает события и настройки type=vaccination, проверяя форму value.
func TestVaccinationType_Import(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	date := futureDate(30)

	body := importRequestBody(
		[]map[string]any{{"local_id": "ev-vac", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-01T08:00:00Z",
			"type": "vaccination", "value": map[string]any{"name": "Rabies"}}},
		[]map[string]any{importPlan("plan-extra", futureDate(10), "08:00",
			map[string]any{"value": map[string]any{"name": "Rabies", "vaccination_date": date}})},
		nil)
	resp := doRequest(t, http.MethodPost, "/import/local-data", body, tokens.AccessToken,
		map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE type = 'vaccination' AND value ->> 'name' = 'Rabies'`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE type = 'vaccination' AND value ->> 'vaccination_date' = $1`, date))

	bad := importRequestBody(
		[]map[string]any{{"local_id": "ev-bad", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-01T08:00:00Z",
			"type": "vaccination", "value": map[string]any{"label": "Rabies"}}},
		nil, nil)
	badResp := doUnvalidatedRequest(t, http.MethodPost, "/import/local-data", bad, tokens.AccessToken,
		map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusBadRequest, badResp.status, "%s", badResp.body)
}
