//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"myauthservice/database"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Помощники.
// ---------------------------------------------------------------------------

func vpSetup(t *testing.T) (token, petID string) {
	t.Helper()
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	return tokens.AccessToken, createPet(t, tokens.AccessToken, "Барсик")
}

func createRecord(t *testing.T, token, path string, body any) string {
	t.Helper()
	resp := doRequest(t, http.MethodPost, path, body, token)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	var created idResponse
	resp.decode(t, &created)
	require.NotEmpty(t, created.ID)
	return created.ID
}

func createMedication(t *testing.T, token, petID string, body map[string]any) string {
	t.Helper()
	return createRecord(t, token, "/pet/"+petID+"/medications?tz=UTC", body)
}

func getMedication(t *testing.T, token, id string) medicationBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/medications/"+id+"?tz=UTC", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var medication medicationBody
	resp.decode(t, &medication)
	return medication
}

func expectStatus(t *testing.T, status int, method, path string, body any, token string) apiResponse {
	t.Helper()
	resp := doRequest(t, method, path, body, token)
	require.Equalf(t, status, resp.status, "%s %s: %s", method, path, resp.body)
	return resp
}

type upcomingBody struct {
	Items []struct {
		ID             string `json:"id"`
		PlanID         string `json:"plan_id"`
		RemindAt       string `json:"remind_at"`
		Type           string `json:"type"`
		RemainingAfter *int   `json:"remaining_after"`
		Value          struct {
			Name      string `json:"name"`
			Reason    string `json:"reason"`
			VisitDate string `json:"visit_date"`
			VisitTime string `json:"visit_time"`
		} `json:"value"`
	} `json:"items"`
}

func upcomingReminders(t *testing.T, token string) upcomingBody {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, "/reminders/upcoming", nil, token)
	var body upcomingBody
	resp.decode(t, &body)
	return body
}

type eventBodyWithMedication struct {
	ID           string  `json:"id"`
	Type         string  `json:"type"`
	Date         string  `json:"date"`
	Notes        *string `json:"notes"`
	MedicationID *string `json:"medication_id"`
}

func getEvent(t *testing.T, token, id string) eventBodyWithMedication {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, "/events/"+id, nil, token)
	var event eventBodyWithMedication
	resp.decode(t, &event)
	return event
}

func completeReminder(t *testing.T, token, reminderID string, done bool) *string {
	t.Helper()
	pastReminder(t, reminderID)
	resp := expectStatus(t, http.StatusOK, http.MethodPost, "/reminders/"+reminderID+"/complete", map[string]any{"done": done}, token)
	var body struct {
		FactEventID *string `json:"fact_event_id"`
	}
	resp.decode(t, &body)
	return body.FactEventID
}

// ---------------------------------------------------------------------------
// Этапы, потолок 60 и пополнение набора.
// ---------------------------------------------------------------------------

// Этапы идут подряд, доза этапа становится заметкой напоминания; настройки
// набора отражают действующий этап; расписание из нескольких этапов из
// календаря не меняется.
func TestMedication_Stages(t *testing.T) {
	token, petID := vpSetup(t)
	id := createMedication(t, token, petID, map[string]any{
		"name": "Преднизолон", "dosage": "1 таблетка", "as_needed": false, "start_date": futureDate(1),
		"stages": []map[string]any{
			{"frequency_type": "daily", "duration_days": 2, "times": []map[string]any{{"time": "09:00", "dose_note": "2 таблетки"}}},
			{"frequency_type": "every_n_days", "interval_days": 2, "times": []map[string]any{{"time": "10:00", "dose_note": "½ таблетки"}}},
		},
		"end_date": futureDate(7), "add_reminders": true,
	})

	medication := getMedication(t, token, id)
	require.Len(t, medication.Stages, 2)
	require.Equal(t, 2, *medication.Stages[0].DurationDays)
	require.True(t, medication.Reminders.Enabled)
	require.Equal(t, 5, medication.Reminders.Remaining)
	require.Equal(t, 0, medication.Reminders.CanAdd)
	require.Equal(t, futureDate(1)+"T09:00:00Z", *medication.NextDose)
	require.False(t, medication.IsCompleted)

	raw := expectStatus(t, http.StatusOK, http.MethodGet, "/medications/"+id+"?tz=UTC", nil, token)
	var created struct {
		CreatedAt time.Time `json:"created_at"`
	}
	raw.decode(t, &created)
	require.WithinDuration(t, time.Now(), created.CreatedAt, time.Minute)

	plan := getReminderPlan(t, token, *medication.ReminderPlanID)
	require.Equal(t, "daily", plan.FrequencyType, "до начала курса действует первый этап")
	require.Equal(t, []string{"09:00"}, plan.Times)
	require.Equal(t, futureDate(1), plan.StartDate)
	require.Equal(t, futureDate(2), *plan.EndDate)

	var times []string
	var notes []string
	for _, ref := range plan.Reminders {
		times = append(times, ref.RemindAt)
		notes = append(notes, *getReminder(t, token, ref.ID).Notes)
	}
	require.Equal(t, []string{
		futureDate(1) + "T09:00:00Z", futureDate(2) + "T09:00:00Z",
		futureDate(3) + "T10:00:00Z", futureDate(5) + "T10:00:00Z", futureDate(7) + "T10:00:00Z",
	}, times)
	require.Equal(t, []string{"2 таблетки", "2 таблетки", "½ таблетки", "½ таблетки", "½ таблетки"}, notes)

	conflict := expectStatus(t, http.StatusConflict, http.MethodPatch, "/reminder-plans/"+plan.ID+"?tz=UTC", map[string]any{
		"frequency_type": "daily", "times": []string{"09:00"}, "start_date": futureDate(1),
	}, token)
	require.Contains(t, string(conflict.body), "CONFLICT")

	// Действующий этап вычисляется при чтении: курс сдвигается в прошлое без
	// изменения настроек.
	_, err := database.DB.Exec(`UPDATE medication SET start_date = $1, end_date = $2 WHERE id = $3`, futureDate(-3), futureDate(3), id)
	require.NoError(t, err)
	plan = getReminderPlan(t, token, plan.ID)
	require.Equal(t, "every_n_days", plan.FrequencyType)
	require.Equal(t, 2, *plan.IntervalDays)
	require.Equal(t, futureDate(-1), plan.StartDate)
	reminder := getReminder(t, token, plan.Reminders[0].ID)
	require.Equal(t, "every_n_days", reminder.FrequencyType)
	require.Equal(t, []string{"10:00"}, reminder.Times)
}

// Набор держит не больше 60 будущих напоминаний; об их окончании сообщает
// remaining_after; «Добавить напоминания» продолжает расписание после
// последнего созданного.
func TestMedication_RemindersTopUpAndRemainingAfter(t *testing.T) {
	token, petID := vpSetup(t)
	body := medicationRequest(futureDate(1), "", "08:00")
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)

	medication := getMedication(t, token, id)
	require.Equal(t, 60, medication.Reminders.Remaining)
	require.Equal(t, 0, medication.Reminders.CanAdd)
	for _, item := range upcomingReminders(t, token).Items {
		require.Equal(t, "medication", item.Type)
	}
	upcoming := upcomingReminders(t, token)
	require.Len(t, upcoming.Items, 60)
	require.Nil(t, upcoming.Items[0].RemainingAfter)
	require.Nil(t, upcoming.Items[53].RemainingAfter, "после этого остаётся 6")
	require.Equal(t, 5, *upcoming.Items[54].RemainingAfter)
	require.Equal(t, 0, *upcoming.Items[59].RemainingAfter)

	// Прошедшие напоминания освобождают место в наборе: четыре ближайших
	// переносятся в прошлое.
	_, err := database.DB.Exec(`
		UPDATE reminder SET remind_at = remind_at - interval '1000 days'
		WHERE id IN (SELECT id FROM reminder WHERE plan_id = $1 ORDER BY remind_at LIMIT 4)`, *medication.ReminderPlanID)
	require.NoError(t, err)
	medication = getMedication(t, token, id)
	require.Equal(t, 56, medication.Reminders.Remaining)
	require.Equal(t, 4, medication.Reminders.CanAdd)

	added := expectStatus(t, http.StatusOK, http.MethodPost, "/medications/"+id+"/reminders?tz=UTC", nil, token)
	added.decode(t, &medication)
	require.Equal(t, 60, medication.Reminders.Remaining)
	require.Equal(t, 64, countRows(t, `SELECT COUNT(*) FROM reminder`))

	// Конечный курс: расписание не продолжается — remaining_after не нужен.
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/medications/"+id+"?tz=UTC",
		map[string]any{"end_date": futureDate(3), "regenerate_reminders": true}, token)
	for _, item := range upcomingReminders(t, token).Items {
		require.Nil(t, item.RemainingAfter)
	}
}

// Исчерпание набора напоминаний их не отключает; «удалить все» из календаря и
// из лекарства — отключает.
func TestMedication_RemindersEnabledState(t *testing.T) {
	token, petID := vpSetup(t)
	body := medicationRequest(futureDate(1), "", "08:00")
	body["end_date"] = futureDate(1)
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)
	medication := getMedication(t, token, id)
	plan := getReminderPlan(t, token, *medication.ReminderPlanID)

	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/reminders/"+plan.Reminders[0].ID, nil, token)
	medication = getMedication(t, token, id)
	require.Nil(t, medication.ReminderPlanID)
	require.True(t, medication.Reminders.Enabled, "напоминания закончились, но нужны")
	require.Equal(t, 0, medication.Reminders.Remaining)
	require.Equal(t, 1, medication.Reminders.CanAdd)

	// DELETE без набора, но с включёнными напоминаниями отключает их.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/medications/"+id+"/reminders", nil, token)
	require.False(t, getMedication(t, token, id).Reminders.Enabled)
	expectStatus(t, http.StatusNotFound, http.MethodDelete, "/medications/"+id+"/reminders", nil, token)

	expectStatus(t, http.StatusOK, http.MethodPost, "/medications/"+id+"/reminders?tz=UTC", nil, token)
	medication = getMedication(t, token, id)
	require.True(t, medication.Reminders.Enabled)
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/reminder-plans/"+*medication.ReminderPlanID, nil, token)
	medication = getMedication(t, token, id)
	require.False(t, medication.Reminders.Enabled)
	require.Nil(t, medication.ReminderPlanID)

	// Набора нет и добавить нечего — 400.
	past := createMedication(t, token, petID, medicationRequest("2020-01-01", "2020-01-02", "08:00"))
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/medications/"+past+"/reminders?tz=UTC", nil, token)
}

// «Изменить все» из календаря у лекарства из одного этапа применяется к
// лекарству и возобновляет напоминания.
func TestMedication_PlanPatchSingleStageClearsFinished(t *testing.T) {
	token, petID := vpSetup(t)
	body := medicationRequest(futureDate(-2), "", "08:00")
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)
	medication := getMedication(t, token, id)
	planID := *medication.ReminderPlanID
	pastReminder(t, getReminderPlan(t, token, planID).Reminders[0].ID)

	expectStatus(t, http.StatusOK, http.MethodPost, "/medications/"+id+"/finish?tz=UTC", map[string]any{"date": futureDate(0)}, token)
	medication = getMedication(t, token, id)
	require.NotNil(t, medication.ReminderPlanID, "прошедшее неотмеченное напоминание остаётся")
	require.True(t, medication.IsCompleted)

	expectStatus(t, http.StatusOK, http.MethodPatch, "/reminder-plans/"+planID+"?tz=UTC", map[string]any{
		"frequency_type": "daily", "times": []string{"11:00"}, "start_date": futureDate(1), "end_date": futureDate(2),
	}, token)
	medication = getMedication(t, token, id)
	require.False(t, medication.IsCompleted)
	require.Nil(t, medication.FinishedOn)
	require.True(t, medication.Reminders.Enabled)
	require.Equal(t, 2, medication.Reminders.Remaining)
	require.Equal(t, futureDate(1), *medication.StartDate)
	require.Equal(t, "11:00", medication.Stages[0].Times[0].Time)
}

func TestMedication_FinishAndResume(t *testing.T) {
	token, petID := vpSetup(t)
	body := medicationRequest(futureDate(-3), "", "08:00")
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)
	finish := "/medications/" + id + "/finish?tz=UTC"
	resume := "/medications/" + id + "/resume?tz=UTC"

	// Возобновление незавершённого — 200 без изменений.
	expectStatus(t, http.StatusOK, http.MethodPost, resume, nil, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, finish, map[string]any{"date": futureDate(1)}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, finish, map[string]any{"date": futureDate(-4)}, token)

	resp := expectStatus(t, http.StatusOK, http.MethodPost, finish, map[string]any{"date": futureDate(-1)}, token)
	var medication medicationBody
	resp.decode(t, &medication)
	require.Equal(t, futureDate(-1), *medication.FinishedOn)
	require.True(t, medication.IsCompleted)
	require.False(t, medication.Reminders.Enabled)
	require.Nil(t, medication.NextDose)
	require.Nil(t, medication.ReminderPlanID, "все напоминания были будущими")
	require.Equal(t, 0, medication.Reminders.CanAdd)
	expectStatus(t, http.StatusConflict, http.MethodPost, finish, map[string]any{"date": futureDate(0)}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/medications/"+id+"/reminders?tz=UTC", nil, token)

	resp = expectStatus(t, http.StatusOK, http.MethodPost, resume, nil, token)
	resp.decode(t, &medication)
	require.Nil(t, medication.FinishedOn)
	require.False(t, medication.IsCompleted)
	require.Nil(t, medication.ReminderPlanID, "напоминания не восстанавливаются")

	// Прошедшая дата окончания: курс завершён, возобновить и завершить нельзя.
	old := createMedication(t, token, petID, medicationRequest("2020-01-01", "2020-01-02", "08:00"))
	require.True(t, getMedication(t, token, old).IsCompleted)
	expectStatus(t, http.StatusConflict, http.MethodPost, "/medications/"+old+"/resume?tz=UTC", nil, token)
	expectStatus(t, http.StatusConflict, http.MethodPost, "/medications/"+old+"/finish?tz=UTC", map[string]any{"date": "2020-01-02"}, token)

	// «По необходимости» тоже завершается, нижней границы даты нет.
	needed := createMedication(t, token, petID, map[string]any{"name": "Капли", "dosage": "1", "as_needed": true})
	expectStatus(t, http.StatusOK, http.MethodPost, "/medications/"+needed+"/finish?tz=UTC", map[string]any{"date": "2000-01-01"}, token)

	// Порядок списка: незавершённые по ближайшему приёму, затем завершённые по
	// дате окончания убыв.
	soon := createMedication(t, token, petID, medicationRequest(futureDate(3), "", "08:00"))
	var order []string
	for _, item := range listMedications(t, token, petID) {
		order = append(order, item.ID)
	}
	require.Equal(t, []string{id, soon, old, needed}, order)
}

// ---------------------------------------------------------------------------
// Факты приёма и ссылка события на лекарство.
// ---------------------------------------------------------------------------

func TestMedication_IntakeFactsAndEventLink(t *testing.T) {
	token, petID := vpSetup(t)
	otherPet := createPet(t, token, "Мурка")
	body := medicationRequest(futureDate(1), "", "08:00")
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)
	medication := getMedication(t, token, id)
	require.Nil(t, medication.LastIntakeAt)
	plan := getReminderPlan(t, token, *medication.ReminderPlanID)

	factID := completeReminder(t, token, plan.Reminders[0].ID, true)
	require.NotNil(t, factID)
	fact := getEvent(t, token, *factID)
	require.Equal(t, id, *fact.MedicationID)
	require.Equal(t, "medication", fact.Type)
	require.Equal(t, "1 tablet", *fact.Notes)
	require.Equal(t, fact.Date, *getMedication(t, token, id).LastIntakeAt)

	event := func(eventType string, value map[string]any, pets ...string) map[string]any {
		return map[string]any{"pet_ids": pets, "date": "2024-05-01T08:00:00Z", "type": eventType, "value": value, "medication_id": id}
	}
	intake := map[string]any{"name": "Amoxicillin"}
	medicines := map[string]any{"category": "medicines", "price": 450}
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", event("medication", intake, otherPet), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", event("medication", intake, petID, otherPet), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", event("purchase", map[string]any{"category": "food", "price": 1}, petID), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", event("purchase", medicines, otherPet), token)
	unknown := event("medication", intake, petID)
	unknown["medication_id"] = uuid.NewString()
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", unknown, token)

	manual := createRecord(t, token, "/events", event("medication", intake, petID))
	purchase := createRecord(t, token, "/events", event("purchase", medicines, otherPet, petID))
	require.Equal(t, id, *getEvent(t, token, manual).MedicationID)

	linked := expectStatus(t, http.StatusOK, http.MethodGet, "/pet/"+petID+"/events?medication_id="+id, nil, token)
	var page struct {
		Items []eventBodyWithMedication `json:"items"`
		Total int                       `json:"total"`
	}
	linked.decode(t, &page)
	require.Equal(t, 3, page.Total)
	for _, item := range page.Items {
		require.Equal(t, id, *item.MedicationID)
	}
	require.Equal(t, http.StatusBadRequest, doUnvalidatedRequest(t, http.MethodGet, "/pet/"+petID+"/events?medication_id=x", nil, token).status)

	// Связь сохраняется, пока тип, категория и питомцы её допускают.
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/events/"+purchase, map[string]any{"notes": "аптека"}, token)
	require.NotNil(t, getEvent(t, token, purchase).MedicationID)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/events/"+purchase, map[string]any{"pet_ids": []string{petID}}, token)
	require.NotNil(t, getEvent(t, token, purchase).MedicationID)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/events/"+purchase, map[string]any{"value": map[string]any{"category": "toys", "price": 1}}, token)
	require.Nil(t, getEvent(t, token, purchase).MedicationID)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/events/"+manual, map[string]any{"pet_ids": []string{otherPet}}, token)
	require.Nil(t, getEvent(t, token, manual).MedicationID)

	// «Изменить это»: новая запись связывается переданным medication_id.
	plan = getReminderPlan(t, token, plan.ID)
	detached := doRequest(t, http.MethodPost, "/reminders/"+plan.Reminders[0].ID+"/detach", map[string]any{
		"event": event("medication", intake, petID),
	}, token, map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusCreated, detached.status, "%s", detached.body)
	var detachedBody struct {
		Event eventBodyWithMedication `json:"event"`
	}
	detached.decode(t, &detachedBody)
	require.Equal(t, id, *detachedBody.Event.MedicationID)

	// Удаление лекарства оставляет факты и их связь; новые связи с ним — 400.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/medications/"+id, nil, token)
	require.Equal(t, id, *getEvent(t, token, *factID).MedicationID)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, "/events/"+*factID, map[string]any{"notes": "после удаления"}, token)
	require.Equal(t, id, *getEvent(t, token, *factID).MedicationID)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", event("medication", intake, petID), token)
}

// Изменение дат и этапов: валидация и очистка finished_on.
func TestMedication_PatchScheduleValidation(t *testing.T) {
	token, petID := vpSetup(t)
	id := createMedication(t, token, petID, medicationRequest(futureDate(1), futureDate(5), "08:00"))
	path := "/medications/" + id + "?tz=UTC"

	expectStatus(t, http.StatusBadRequest, http.MethodPatch, path, map[string]any{"end_date": futureDate(0)}, token)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, path, map[string]any{"end_date": nil}, token)
	require.Nil(t, getMedication(t, token, id).EndDate)

	expectStatus(t, http.StatusNoContent, http.MethodPatch, path, map[string]any{"as_needed": true}, token)
	medication := getMedication(t, token, id)
	require.True(t, medication.AsNeeded)
	require.Nil(t, medication.StartDate)
	require.Nil(t, medication.Stages)
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, path, map[string]any{"as_needed": false}, token)
}

// next_dose не зависит от набора напоминаний и считается по этапам.
func TestMedication_NextDoseWithoutPlan(t *testing.T) {
	token, petID := vpSetup(t)
	id := createMedication(t, token, petID, medicationRequest(futureDate(2), "", "08:00"))
	medication := getMedication(t, token, id)
	next, err := time.Parse(time.RFC3339, *medication.NextDose)
	require.NoError(t, err)
	require.Equal(t, futureDate(2)+"T08:00:00Z", next.Format(time.RFC3339))
	require.False(t, medication.Reminders.Enabled)
	require.Equal(t, 60, medication.Reminders.CanAdd)
}

// Набор лекарства мягко удалённого питомца не дублируется: «Добавить
// напоминания» видит существующий.
func TestMedication_RemindersOfSoftDeletedPetAreNotDuplicated(t *testing.T) {
	token, petID := vpSetup(t)
	body := medicationRequest(futureDate(1), "", "08:00")
	body["add_reminders"] = true
	id := createMedication(t, token, petID, body)

	expectStatus(t, http.StatusNoContent, http.MethodPut, "/pet/"+petID, map[string]any{"is_deleted": true}, token)
	expectStatus(t, http.StatusOK, http.MethodPost, "/medications/"+id+"/reminders?tz=UTC", nil, token)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

func TestMedication_TodayIntakesCount(t *testing.T) {
	token, petID := vpSetup(t)
	id := createMedication(t, token, petID, map[string]any{"name": "Капли", "dosage": "1", "as_needed": true})
	require.Equal(t, 0, getMedication(t, token, id).TodayIntakes)

	intake := func(at time.Time) string {
		return createRecord(t, token, "/events", map[string]any{
			"pet_ids": []string{petID}, "date": at.UTC().Format(time.RFC3339), "type": "medication",
			"value": map[string]any{"name": "Капли"}, "medication_id": id,
		})
	}
	now := time.Now().UTC()
	intake(now.AddDate(0, 0, -2))
	require.Equal(t, 0, getMedication(t, token, id).TodayIntakes)

	today := intake(now)
	intake(now)
	require.Equal(t, 2, getMedication(t, token, id).TodayIntakes)
	require.Equal(t, 2, listMedications(t, token, petID)[0].TodayIntakes)

	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/events/"+today, nil, token)
	require.Equal(t, 1, getMedication(t, token, id).TodayIntakes)
}
