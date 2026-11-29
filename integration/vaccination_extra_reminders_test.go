//go:build integration

package integration

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"myauthservice/database"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Напоминания запланированной вакцинации: на плановую дату и дополнительные
// (см. «Вакцинации — Backend»).

type vaccinationExtraBody struct {
	PlanID string `json:"plan_id"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

type vaccinationItemBody struct {
	ID                  string                 `json:"id"`
	Name                string                 `json:"name"`
	ScheduledDate       *string                `json:"scheduled_date"`
	AdministeredDate    *string                `json:"administered_date"`
	AdministeredTime    *string                `json:"administered_time"`
	ReminderTime        *string                `json:"reminder_time"`
	ReminderRepeat      string                 `json:"reminder_repeat"`
	ReminderPlanID      *string                `json:"reminder_plan_id"`
	PreviousID          *string                `json:"previous_vaccination_id"`
	HasSuccessor        bool                   `json:"has_successor"`
	BatchID             *string                `json:"batch_id"`
	Manufacturer        *string                `json:"manufacturer"`
	BatchNumber         *string                `json:"batch_number"`
	BatchExpiresOn      *string                `json:"batch_expires_on"`
	Clinic              *string                `json:"clinic"`
	Veterinarian        *string                `json:"veterinarian"`
	AdministeredEventID *string                `json:"administered_event_id"`
	ExtraReminders      []vaccinationExtraBody `json:"extra_reminders"`
}

func listVaccinations(t *testing.T, token, petID string) []vaccinationItemBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/pet/"+petID+"/vaccinations", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []vaccinationItemBody `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

func extraReminder(date, timeOfDay string) map[string]any {
	return map[string]any{"date": date, "time": timeOfDay}
}

func plannedRequest(extra map[string]any) map[string]any {
	body := map[string]any{"name": "Rabies", "scheduled_date": futureDate(30)}
	for key, value := range extra {
		body[key] = value
	}
	return body
}

// createVaccinationWithExtras планирует вакцинацию на futureDate(30) с
// напоминанием (10:00) и двумя дополнительными (futureDate(10) 08:00 и
// futureDate(20) 09:00).
func createVaccinationWithExtras(t *testing.T, token, petID string) (vaccinationID string, item vaccinationItemBody) {
	t.Helper()
	id := createVaccinationReturningID(t, token, petID, plannedRequest(map[string]any{
		"reminder_time": "10:00", "add_reminder": true,
		"extra_reminders": []map[string]any{
			extraReminder(futureDate(20), "09:00"),
			extraReminder(futureDate(10), "08:00"),
		},
	}))
	return id, getVaccination(t, token, id)
}

func TestVaccinationExtras_CreateAndList(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	require.Nil(t, item.AdministeredDate)
	require.Nil(t, item.AdministeredEventID)
	require.Equal(t, futureDate(30), *item.ScheduledDate)
	require.Equal(t, "10:00", *item.ReminderTime)
	require.NotNil(t, item.ReminderPlanID)
	require.Empty(t, listPetEvents(t, tokens.AccessToken, petID))

	// По возрастанию момента, в часовом поясе настроек.
	require.Len(t, item.ExtraReminders, 2)
	require.Equal(t, futureDate(10), item.ExtraReminders[0].Date)
	require.Equal(t, "08:00", item.ExtraReminders[0].Time)
	require.Equal(t, futureDate(20), item.ExtraReminders[1].Date)

	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND source_id = $1`, id))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination_extra' AND source_id = $1`, id))
	require.Equal(t, 3, countRows(t, `SELECT COUNT(*) FROM reminder`))
	extra := getReminderPlan(t, tokens.AccessToken, item.ExtraReminders[0].PlanID)
	require.Equal(t, "vaccination_extra", extra.Source)
	require.Equal(t, "Rabies", *extra.SourceTitle)
	require.Equal(t, "once", extra.FrequencyType)
	require.Equal(t, futureDate(10)+"T08:00:00Z", extra.Reminders[0].RemindAt)
}

// Дополнительные напоминания не зависят от add_reminder; следующая прививка
// сделанной получает свои напоминания.
func TestVaccinationExtras_WithoutMainReminderAndNext(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	done := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-01-01", "next_date": futureDate(30),
		"extra_reminders": []map[string]any{extraReminder(futureDate(5), "12:00")},
	})
	items := listVaccinations(t, tokens.AccessToken, petID)
	require.Len(t, items, 2)
	next := items[0]
	require.Equal(t, done, *next.PreviousID)
	require.Nil(t, next.ReminderPlanID)
	require.Equal(t, "none", next.ReminderRepeat)
	require.Len(t, next.ExtraReminders, 1)
	require.Empty(t, items[1].ExtraReminders)
	require.Len(t, listPetEvents(t, tokens.AccessToken, petID), 1)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

func TestVaccinationExtras_CreateValidation(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	path := "/pet/" + petID + "/vaccinations?tz=UTC"

	six := make([]map[string]any, 6)
	for i := range six {
		six[i] = extraReminder(futureDate(5+i), "08:00")
	}
	cases := map[string]map[string]any{
		"у сделанной без next_date": {
			"name": "Rabies", "administered_date": "2024-01-01",
			"extra_reminders": []map[string]any{extraReminder(futureDate(5), "08:00")},
		},
		"более пяти": plannedRequest(map[string]any{"extra_reminders": six}),
		"в прошлом":  plannedRequest(map[string]any{"extra_reminders": []map[string]any{extraReminder("2020-01-01", "08:00")}}),
		"позже плановой": plannedRequest(map[string]any{
			"extra_reminders": []map[string]any{extraReminder(futureDate(31), "10:01")},
		}),
		"совпадение между собой": plannedRequest(map[string]any{
			"extra_reminders": []map[string]any{extraReminder(futureDate(5), "08:00"), extraReminder(futureDate(5), "08:00")},
		}),
		"совпадение с основным": plannedRequest(map[string]any{
			"add_reminder": true, "reminder_time": "10:00",
			"extra_reminders": []map[string]any{extraReminder(futureDate(30), "10:00")},
		}),
	}
	for name, body := range cases {
		// Лимит в пять элементов закреплён и в спецификации, поэтому запрос
		// с шестью проходит мимо валидации контракта.
		send := doRequest
		if name == "более пяти" {
			send = doUnvalidatedRequest
		}
		resp := send(t, http.MethodPost, path, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
	require.Empty(t, listVaccinations(t, tokens.AccessToken, petID))
	require.Empty(t, listPetEvents(t, tokens.AccessToken, petID))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

// Повтор с тем же Idempotency-Key не создаёт ни вакцинаций, ни напоминаний.
func TestVaccinationExtras_IdempotentCreate(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	body := map[string]any{
		"name": "Rabies", "administered_date": "2024-01-01", "next_date": futureDate(30), "reminder_time": "10:00",
		"add_reminder":    true,
		"extra_reminders": []map[string]any{extraReminder(futureDate(10), "08:00")},
	}
	headers := map[string]string{"Idempotency-Key": uuid.NewString()}
	path := "/pet/" + petID + "/vaccinations?tz=UTC"
	first := doRequest(t, http.MethodPost, path, body, tokens.AccessToken, headers)
	require.Equalf(t, http.StatusCreated, first.status, "%s", first.body)
	second := doRequest(t, http.MethodPost, path, body, tokens.AccessToken, headers)
	require.Equalf(t, http.StatusCreated, second.status, "%s", second.body)
	var a, b idResponse
	first.decode(t, &a)
	second.decode(t, &b)
	require.Equal(t, a.ID, b.ID)

	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Len(t, listPetEvents(t, tokens.AccessToken, petID), 1)
}

// PATCH: полный итоговый набор дополнительных напоминаний — обновление на
// месте по plan_id, создание без plan_id, жёсткое удаление отсутствующих;
// не переданный набор не меняется.
func TestVaccinationExtras_PatchFullSet(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	path := "/vaccinations/" + id + "?tz=UTC"
	keptID, droppedID := item.ExtraReminders[0].PlanID, item.ExtraReminders[1].PlanID

	rename := doRequest(t, http.MethodPatch, path, map[string]any{"name": "Rabies 2"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, rename.status, "%s", rename.body)
	require.Len(t, getVaccination(t, tokens.AccessToken, id).ExtraReminders, 2)
	require.Equal(t, "Rabies 2", getReminderPlan(t, tokens.AccessToken, keptID).Value.Name)

	patch := doRequest(t, http.MethodPatch, path, map[string]any{
		"extra_reminders": []map[string]any{
			{"plan_id": keptID, "date": futureDate(12), "time": "07:30"},
			extraReminder(futureDate(15), "18:00"),
		},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, patch.status, "%s", patch.body)

	updated := getVaccination(t, tokens.AccessToken, id)
	require.Len(t, updated.ExtraReminders, 2)
	require.Equal(t, keptID, updated.ExtraReminders[0].PlanID, "обновление на месте сохраняет plan_id")
	require.Equal(t, futureDate(12), updated.ExtraReminders[0].Date)
	require.Equal(t, "07:30", updated.ExtraReminders[0].Time)
	require.NotEqual(t, droppedID, updated.ExtraReminders[1].PlanID)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE id = $1`, droppedID))
	require.Equal(t, futureDate(12)+"T07:30:00Z", getReminderPlan(t, tokens.AccessToken, keptID).Reminders[0].RemindAt)

	// plan_id основного напоминания либо чужой — 400.
	for _, planID := range []string{*item.ReminderPlanID, uuid.NewString()} {
		resp := doRequest(t, http.MethodPatch, path, map[string]any{
			"extra_reminders": []map[string]any{{"plan_id": planID, "date": futureDate(12), "time": "07:30"}},
		}, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)
	}

	clear := doRequest(t, http.MethodPatch, path, map[string]any{"extra_reminders": []map[string]any{}}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, clear.status, "%s", clear.body)
	updated = getVaccination(t, tokens.AccessToken, id)
	require.Empty(t, updated.ExtraReminders)
	require.NotNil(t, updated.ReminderPlanID, "основное напоминание не затронуто")
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

// Дополнительные не позже плановой даты: перенос раньше любого из них — 400;
// плановая дата не очищается; add_reminder=false удаляет только основное.
func TestVaccinationExtras_ScheduledDateInvariant(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	path := "/vaccinations/" + id + "?tz=UTC"

	tooEarly := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(15)}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, tooEarly.status, "%s", tooEarly.body)
	require.Equal(t, futureDate(30), *getVaccination(t, tokens.AccessToken, id).ScheduledDate)

	ok := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(40), "reminder_time": "11:00"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, ok.status, "%s", ok.body)
	require.Equal(t, futureDate(40)+"T11:00:00Z", getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID).Reminders[0].RemindAt)

	cleared := doUnvalidatedRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": nil, "administered_date": "2024-01-01"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, cleared.status, "%s", cleared.body)

	off := doRequest(t, http.MethodPatch, path, map[string]any{"add_reminder": false}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, off.status, "%s", off.body)
	updated := getVaccination(t, tokens.AccessToken, id)
	require.Nil(t, updated.ReminderPlanID)
	require.Len(t, updated.ExtraReminders, 2)
}

// Календарь: перенос дополнительного напоминания не меняет плановую дату;
// перенос позже неё либо основного раньше дополнительного — 400; замена одного
// напоминания — 409.
func TestVaccinationExtras_CalendarReschedule(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	extraPath := "/reminder-plans/" + item.ExtraReminders[0].PlanID + "?tz=UTC"
	mainPath := "/reminder-plans/" + *item.ReminderPlanID + "?tz=UTC"

	once := func(date, timeOfDay string) map[string]any {
		return map[string]any{"frequency_type": "once", "times": []string{timeOfDay}, "start_date": date}
	}

	ok := doRequest(t, http.MethodPatch, extraPath, once(futureDate(11), "06:00"), tokens.AccessToken)
	require.Equalf(t, http.StatusOK, ok.status, "%s", ok.body)
	updated := getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, futureDate(30), *updated.ScheduledDate)
	require.Equal(t, "10:00", *updated.ReminderTime)
	require.Equal(t, futureDate(11), updated.ExtraReminders[0].Date)

	later := doRequest(t, http.MethodPatch, extraPath, once(futureDate(31), "06:00"), tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, later.status, "%s", later.body)
	sameAsMain := doRequest(t, http.MethodPatch, extraPath, once(futureDate(30), "10:00"), tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, sameAsMain.status, "%s", sameAsMain.body)
	earlierMain := doRequest(t, http.MethodPatch, mainPath, once(futureDate(15), "10:00"), tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, earlierMain.status, "%s", earlierMain.body)

	moved := doRequest(t, http.MethodPatch, mainPath, once(futureDate(45), "16:20"), tokens.AccessToken)
	require.Equalf(t, http.StatusOK, moved.status, "%s", moved.body)
	updated = getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, futureDate(45), *updated.ScheduledDate)
	require.Equal(t, "16:20", *updated.ReminderTime)

	extra := getReminderPlan(t, tokens.AccessToken, item.ExtraReminders[0].PlanID)
	detach := doRequest(t, http.MethodPost, "/reminders/"+extra.Reminders[0].ID+"/detach", map[string]any{
		"event": map[string]any{"pet_ids": []string{petID}, "date": "2024-01-01T08:00:00Z", "type": "other", "value": map[string]any{"label": "x"}},
	}, tokens.AccessToken, map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusConflict, detach.status, "%s", detach.body)
}

// Дополнительное напоминание отмечается и удаляется в календаре, прививка
// остаётся запланированной.
func TestVaccinationExtras_ExtraReminderMarkAndDelete(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)

	extra := getReminderPlan(t, tokens.AccessToken, item.ExtraReminders[0].PlanID)
	pastReminder(t, extra.Reminders[0].ID)
	done := doRequest(t, http.MethodPost, "/reminders/"+extra.Reminders[0].ID+"/complete", map[string]any{"done": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, done.status, "%s", done.body)
	updated := getVaccination(t, tokens.AccessToken, id)
	require.Nil(t, updated.AdministeredDate)
	require.Len(t, updated.ExtraReminders, 1)
	require.Len(t, listPetEvents(t, tokens.AccessToken, petID), 1)

	rest := getReminderPlan(t, tokens.AccessToken, updated.ExtraReminders[0].PlanID)
	del := doRequest(t, http.MethodDelete, "/reminders/"+rest.Reminders[0].ID, nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, del.status, "%s", del.body)
	require.Empty(t, getVaccination(t, tokens.AccessToken, id).ExtraReminders)
}

// Удаление вакцинации и мягкое удаление питомца жёстко удаляют настройки
// напоминаний.
func TestVaccinationExtras_DeleteCascades(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	id, _ := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	require.Equal(t, 3, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	del := doRequest(t, http.MethodDelete, "/vaccinations/"+id, nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, del.status, "%s", del.body)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder`))

	createVaccinationWithExtras(t, tokens.AccessToken, petID)
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/pet/"+petID, nil, tokens.AccessToken).status)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder`))
}

func importPlan(localID, date, timeOfDay string, extra map[string]any) map[string]any {
	plan := map[string]any{
		"local_id": localID, "pet_local_ids": []string{"local-cat"}, "type": "vaccination",
		"value": map[string]any{"name": "Rabies"}, "frequency_type": "once",
		"times": []string{timeOfDay}, "start_date": date, "tz": "UTC",
		"reminders": []map[string]any{{"local_id": localID + "-r", "remind_at": date + "T" + timeOfDay + ":00Z"}},
	}
	for key, value := range extra {
		plan[key] = value
	}
	return plan
}

func importRequestBody(events, plans, vaccinations []map[string]any) map[string]any {
	if events == nil {
		events = []map[string]any{}
	}
	if plans == nil {
		plans = []map[string]any{}
	}
	if vaccinations == nil {
		vaccinations = []map[string]any{}
	}
	return map[string]any{
		"pets":   []map[string]any{{"local_id": "local-cat", "name": "Барсик", "species": "cat"}},
		"events": events, "reminder_plans": plans, "vaccinations": vaccinations,
	}
}

func importedVaccination(localID string, extra map[string]any) map[string]any {
	v := map[string]any{"local_id": localID, "pet_local_id": "local-cat", "name": "Rabies"}
	for key, value := range extra {
		v[key] = value
	}
	return v
}

// Импорт: запланированная с напоминаниями и общим batch_id, сделанная со
// сведениями, фактом, связью и снимком напоминаний.
func TestImportLocalData_VaccinationStates(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	batch := uuid.NewString()

	body := importRequestBody(
		[]map[string]any{{"local_id": "ev-date", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-01T00:00:00Z",
			"type": "vaccination", "value": map[string]any{"name": "Rabies"}, "has_time": false}},
		[]map[string]any{
			importPlan("plan-main", futureDate(30), "10:00", map[string]any{"repeat_interval_days": 3}),
			importPlan("plan-extra-1", futureDate(10), "08:00", nil),
		},
		[]map[string]any{
			importedVaccination("vac-done", map[string]any{
				"scheduled_date": "2023-12-25", "administered_date": "2024-01-01", "administered_event_local_id": "ev-date",
				"manufacturer": "Nobivac", "batch_number": "B-1", "batch_expires_on": "2025-05-05", "clinic": "Вет", "veterinarian": "Иванов",
				"reminder_snapshot": map[string]any{"add_reminder": true, "reminder_time": "09:00", "reminder_repeat": "none"},
			}),
			importedVaccination("vac-planned", map[string]any{
				"scheduled_date": futureDate(30), "previous_vaccination_local_id": "vac-done", "batch_id": batch,
				"reminder_plan_local_id": "plan-main", "extra_reminder_plan_local_ids": []string{"plan-extra-1"},
			}),
		})
	resp := doRequest(t, http.MethodPost, "/import/local-data", body, tokens.AccessToken, map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)

	var result struct {
		Vaccinations []struct {
			ID string `json:"id"`
		} `json:"vaccinations"`
	}
	resp.decode(t, &result)
	require.Len(t, result.Vaccinations, 2)
	doneID, plannedID := result.Vaccinations[0].ID, result.Vaccinations[1].ID

	done := getVaccination(t, tokens.AccessToken, doneID)
	require.Equal(t, "Nobivac", *done.Manufacturer)
	require.Equal(t, "2025-05-05", *done.BatchExpiresOn)
	require.True(t, done.HasSuccessor)
	require.NotNil(t, done.AdministeredEventID)

	planned := getVaccination(t, tokens.AccessToken, plannedID)
	require.Equal(t, doneID, *planned.PreviousID)
	require.NotNil(t, planned.BatchID)
	require.NotEqual(t, batch, *planned.BatchID, "сервер выдаёт новый batch_id")
	require.Equal(t, "every_3_days", planned.ReminderRepeat)
	require.Len(t, planned.ExtraReminders, 1)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND source_id = $1`, plannedID))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination_extra' AND source_id = $1`, plannedID))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM vaccination WHERE id = $1 AND reminder_snapshot IS NOT NULL`, doneID))
}

// Импорт: недопустимые комбинации — 400, ничего не сохраняется.
func TestImportLocalData_VaccinationRejected(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	plan := importPlan("plan-1", futureDate(30), "09:00", nil)
	planned := map[string]any{"scheduled_date": futureDate(30)}
	vac := func(localID string, extra map[string]any) map[string]any {
		fields := map[string]any{"administered_date": "2024-01-01"}
		for key, value := range extra {
			fields[key] = value
		}
		return importedVaccination(localID, fields)
	}

	cases := map[string]struct {
		plans  []map[string]any
		vacs   []map[string]any
		events []map[string]any
	}{
		"без дат": {vacs: []map[string]any{importedVaccination("v1", nil)}},
		"сведения у запланированной": {vacs: []map[string]any{importedVaccination("v1", map[string]any{"scheduled_date": futureDate(30), "clinic": "Вет"})}},
		"напоминание у сделанной":    {plans: []map[string]any{plan}, vacs: []map[string]any{vac("v1", map[string]any{"reminder_plan_local_id": "plan-1"})}},
		"extra включает основное": {plans: []map[string]any{plan}, vacs: []map[string]any{importedVaccination("v1", map[string]any{
			"scheduled_date": futureDate(30), "reminder_plan_local_id": "plan-1", "extra_reminder_plan_local_ids": []string{"plan-1"},
		})}},
		"extra не найден": {vacs: []map[string]any{importedVaccination("v1", map[string]any{
			"scheduled_date": futureDate(30), "extra_reminder_plan_local_ids": []string{"nope"},
		})}},
		"repeat без ссылки": {plans: []map[string]any{importPlan("plan-1", futureDate(30), "09:00", map[string]any{"repeat_interval_days": 2})},
			vacs: []map[string]any{importedVaccination("v1", planned)}},
		"previous на себя":   {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "v1"})}},
		"previous не найден": {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "nope"})}},
		"два продолжения": {vacs: []map[string]any{vac("v0", nil),
			vac("v1", map[string]any{"previous_vaccination_local_id": "v0"}), vac("v2", map[string]any{"previous_vaccination_local_id": "v0"})}},
		"цикл": {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "v2"}),
			vac("v2", map[string]any{"previous_vaccination_local_id": "v1"})}},
		"event без времени не в полночь": {events: []map[string]any{{"local_id": "e1", "pet_local_ids": []string{"local-cat"},
			"date": "2024-01-01T10:00:00Z", "type": "other", "value": map[string]any{"label": "x"}, "has_time": false}}},
	}
	for name, c := range cases {
		body := importRequestBody(c.events, c.plans, c.vacs)
		resp := doUnvalidatedRequest(t, http.MethodPost, "/import/local-data", body, tokens.AccessToken, map[string]string{"Idempotency-Key": uuid.NewString()})
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM event`))
}

// Список дня: основное напоминание — plan_source=vaccination, дополнительное —
// vaccination_extra; type/value и питомец связанных настроек не меняются,
// расписание — только разовое.
func TestVaccinationExtras_PlanSourceInDayListAndLinkedRules(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	_, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)

	for date, source := range map[string]string{futureDate(10): "vaccination_extra", futureDate(30): "vaccination"} {
		day := doRequest(t, http.MethodGet, "/activities/day?date="+date+"&tz=UTC", nil, tokens.AccessToken)
		require.Equal(t, http.StatusOK, day.status)
		var body struct {
			Items []struct {
				ItemType        string  `json:"item_type"`
				PlanSource      *string `json:"plan_source"`
				PlanSourceTitle *string `json:"plan_source_title"`
			} `json:"items"`
		}
		day.decode(t, &body)
		require.Len(t, body.Items, 1)
		require.Equal(t, "reminder", body.Items[0].ItemType)
		require.Equal(t, source, *body.Items[0].PlanSource)
		require.Equal(t, "Rabies", *body.Items[0].PlanSourceTitle)
	}

	extraPath := "/reminder-plans/" + item.ExtraReminders[0].PlanID + "?tz=UTC"
	for name, body := range map[string]map[string]any{
		"notes": {"notes": "x"},
		"pets":  {"pet_ids": []string{petID}},
		"daily": {"frequency_type": "daily", "times": []string{"08:00"}, "start_date": futureDate(10)},
	} {
		resp := doRequest(t, http.MethodPatch, extraPath, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
}

// GET /reminders/upcoming отдаёт value настроек: у дополнительных есть
// vaccination_date (плановая дата), у основного — только name.
func TestVaccinationExtras_UpcomingRemindersValue(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	createVaccinationWithExtras(t, tokens.AccessToken, petID)

	resp := doRequest(t, http.MethodGet, "/reminders/upcoming", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []struct {
			Type  string `json:"type"`
			Value struct {
				Name            string  `json:"name"`
				VaccinationDate *string `json:"vaccination_date"`
			} `json:"value"`
			RepeatIndex int `json:"repeat_index"`
		} `json:"items"`
	}
	resp.decode(t, &body)
	require.Len(t, body.Items, 3)
	for _, it := range body.Items[:2] {
		require.Equal(t, "vaccination", it.Type)
		require.Equal(t, futureDate(30), *it.Value.VaccinationDate)
	}
	require.Equal(t, "Rabies", body.Items[2].Value.Name)
	require.Nil(t, body.Items[2].Value.VaccinationDate)
}

// Миграция 000030: настройки source=vaccination, чей id не равен ссылке на
// основное напоминание, переводятся в vaccination_extra. Столбец ссылки в той
// миграции ещё назывался next_plan_id.
func TestVaccinationExtras_MigrationBackfillsSource(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)

	_, err := database.DB.Exec(`UPDATE reminder_plan SET source = 'vaccination' WHERE source = 'vaccination_extra'`)
	require.NoError(t, err)

	up, err := os.ReadFile("../database/migrations/000030_reminder_plan_source_vaccination_extra.up.sql")
	require.NoError(t, err)
	// Выполняется только перенос данных: изменение ограничения source из этой
	// миграции вернуло бы общую тестовую базу к прежней схеме.
	update := strings.Index(string(up), "UPDATE reminder_plan")
	require.Positive(t, update)
	_, err = database.DB.Exec(strings.ReplaceAll(string(up)[update:], "next_plan_id", "reminder_plan_id"))
	require.NoError(t, err)

	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND source_id = $1`, id))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination_extra' AND source_id = $1`, id))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND id = $1`, *item.ReminderPlanID))
}
