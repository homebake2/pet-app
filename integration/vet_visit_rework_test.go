//go:build integration

package integration

import (
	"net/http"
	"testing"

	"myauthservice/database"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type visitBody struct {
	ID              string   `json:"id"`
	VisitDate       string   `json:"visit_date"`
	VisitTime       *string  `json:"visit_time"`
	Reason          string   `json:"reason"`
	Cost            *float64 `json:"cost"`
	DiseaseIDs      []string `json:"disease_ids"`
	PreviousVisitID *string  `json:"previous_visit_id"`
	CompletedAt     *string  `json:"completed_at"`
	EventID         *string  `json:"event_id"`
	Reminders       []struct {
		PlanID string `json:"plan_id"`
		Date   string `json:"date"`
		Time   string `json:"time"`
	} `json:"reminders"`
}

func createVisit(t *testing.T, token, petID string, body map[string]any) string {
	t.Helper()
	return createRecord(t, token, "/pet/"+petID+"/vet-visits?tz=UTC", body)
}

func getVisit(t *testing.T, token, id string) visitBody {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, "/vet-visits/"+id, nil, token)
	var visit visitBody
	resp.decode(t, &visit)
	return visit
}

func listVisits(t *testing.T, token, petID string) []visitBody {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, "/pet/"+petID+"/vet-visits", nil, token)
	var body struct {
		Items []visitBody `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

func patchVisit(t *testing.T, status int, token, id string, body map[string]any) apiResponse {
	t.Helper()
	return expectStatus(t, status, http.MethodPatch, "/vet-visits/"+id+"?tz=UTC", body, token)
}

type visitFact struct {
	Type    string `json:"type"`
	Date    string `json:"date"`
	HasTime *bool  `json:"has_time"`
	Value   struct {
		Reason string `json:"reason"`
		Clinic string `json:"clinic"`
	} `json:"value"`
}

func petFacts(t *testing.T, token, petID string) []visitFact {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, "/pet/"+petID+"/events", nil, token)
	var body struct {
		Items []visitFact `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

func reminderAt(date, timeOfDay string) map[string]any {
	return map[string]any{"date": date, "time": timeOfDay}
}

// Прошедший визит сразу состоялся и имеет факт; изменения визита обновляют
// факт; перенос в будущее убирает состояние и факт; удалённый из календаря
// факт создаётся заново только при смене даты или времени.
func TestVetVisit_StateAndFact(t *testing.T) {
	token, petID := vpSetup(t)
	id := createVisit(t, token, petID, map[string]any{
		"visit_date": "2024-03-01", "reason": "Осмотр", "clinic": "Айболит", "cost": 1500.5,
	})
	visit := getVisit(t, token, id)
	require.NotNil(t, visit.CompletedAt)
	require.NotNil(t, visit.EventID)
	require.Equal(t, 1500.5, *visit.Cost)
	require.Nil(t, visit.VisitTime)

	facts := petFacts(t, token, petID)
	require.Len(t, facts, 1)
	require.Equal(t, "vet_visit", facts[0].Type)
	require.Equal(t, "2024-03-01T00:00:00Z", facts[0].Date)
	require.False(t, *facts[0].HasTime)
	require.Equal(t, "Осмотр", facts[0].Value.Reason)
	require.Equal(t, "Айболит", facts[0].Value.Clinic)

	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"reason": "Анализы", "clinic": "", "visit_time": "10:30", "cost": nil})
	facts = petFacts(t, token, petID)
	require.Len(t, facts, 1)
	require.Equal(t, "2024-03-01T10:30:00Z", facts[0].Date)
	require.Nil(t, facts[0].HasTime)
	require.Equal(t, "Анализы", facts[0].Value.Reason)
	require.Empty(t, facts[0].Value.Clinic)
	require.Nil(t, getVisit(t, token, id).Cost)

	// Тип и значение факта меняются только через визит; тип системный.
	eventID := *getVisit(t, token, id).EventID
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, "/events/"+eventID, map[string]any{"value": map[string]any{"reason": "x"}}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, "/events", map[string]any{
		"pet_ids": []string{petID}, "date": "2024-05-01T08:00:00Z", "type": "vet_visit", "value": map[string]any{"reason": "x"},
	}, token)
	require.Equal(t, http.StatusBadRequest, postReminderPlan(t, token, map[string]any{
		"id": uuid.NewString(), "pet_ids": []string{petID}, "type": "vet_visit", "value": map[string]any{"reason": "x"},
		"frequency_type": "once", "times": []string{"09:00"}, "start_date": futureDate(3),
	}, "UTC").status)

	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/events/"+eventID, nil, token)
	require.Nil(t, getVisit(t, token, id).EventID)
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"reason": "Повторный анализ"})
	require.Empty(t, petFacts(t, token, petID), "смена причины факт не восстанавливает")
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"visit_date": "2024-03-02"})
	require.Len(t, petFacts(t, token, petID), 1)

	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"visit_date": futureDate(10), "reminders": []any{reminderAt(futureDate(9), "09:00")}})
	visit = getVisit(t, token, id)
	require.Nil(t, visit.CompletedAt)
	require.Nil(t, visit.EventID)
	require.Len(t, visit.Reminders, 1)
	require.Empty(t, petFacts(t, token, petID))
}

func TestVetVisit_RemindersLifecycle(t *testing.T) {
	token, petID := vpSetup(t)
	day := futureDate(10)
	base := map[string]any{"visit_date": day, "visit_time": "15:00", "reason": "Вакцинация"}
	with := func(reminders ...any) map[string]any {
		body := map[string]any{"visit_date": day, "visit_time": "15:00", "reason": "Вакцинация", "reminders": reminders}
		return body
	}
	path := "/pet/" + petID + "/vet-visits?tz=UTC"
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, with(reminderAt(day, "15:01")), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, with(reminderAt("2020-01-01", "10:00")), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, with(reminderAt(day, "10:00"), reminderAt(day, "10:00")), token)
	require.Empty(t, listVisits(t, token, petID), "ошибка отменяет всю операцию")
	require.Equal(t, http.StatusBadRequest, doUnvalidatedRequest(t, http.MethodPost, "/pet/"+petID+"/vet-visits", base, token).status)

	id := createVisit(t, token, petID, with(reminderAt(futureDate(9), "09:00"), reminderAt(day, "15:00")))
	visit := getVisit(t, token, id)
	require.Nil(t, visit.CompletedAt)
	require.Equal(t, "15:00", *visit.VisitTime)
	require.Len(t, visit.Reminders, 2)
	first, second := visit.Reminders[0], visit.Reminders[1]

	plan := getReminderPlan(t, token, first.PlanID)
	require.Equal(t, "vet_visit", plan.Source)
	require.Equal(t, id, *plan.SourceID)
	require.Equal(t, "Вакцинация", *plan.SourceTitle)
	require.Equal(t, "once", plan.FrequencyType)
	items := upcomingReminders(t, token).Items
	require.Len(t, items, 2)
	require.Equal(t, "vet_visit", items[0].Type)
	require.Equal(t, "Вакцинация", items[0].Value.Reason)
	require.Equal(t, day, items[0].Value.VisitDate)
	require.Equal(t, "15:00", items[0].Value.VisitTime)
	require.Nil(t, items[0].RemainingAfter)
	expectStatus(t, http.StatusOK, http.MethodGet, "/pet/"+petID+"/reminders/upcoming", nil, token)
	expectStatus(t, http.StatusOK, http.MethodGet, "/widget?tz=UTC", nil, token)

	// Перенос визита без reminders сдвигает напоминания на тот же интервал,
	// сохраняя сами напоминания.
	reminderID := plan.Reminders[0].ID
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"visit_date": futureDate(13), "visit_time": "17:00"})
	visit = getVisit(t, token, id)
	require.Equal(t, futureDate(12), visit.Reminders[0].Date)
	require.Equal(t, "11:00", visit.Reminders[0].Time)
	require.Equal(t, futureDate(13), visit.Reminders[1].Date)
	require.Equal(t, "17:00", visit.Reminders[1].Time)
	moved := getReminderPlan(t, token, first.PlanID)
	require.Equal(t, reminderID, moved.Reminders[0].ID)
	require.Equal(t, futureDate(13), upcomingReminders(t, token).Items[0].Value.VisitDate)

	// Явный список: сохранённое по plan_id и без него, перенос и удаление.
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"reminders": []any{
		map[string]any{"plan_id": first.PlanID, "date": futureDate(12), "time": "12:00"},
		reminderAt(futureDate(11), "08:00"),
	}})
	visit = getVisit(t, token, id)
	require.Len(t, visit.Reminders, 2)
	require.Equal(t, futureDate(11), visit.Reminders[0].Date)
	require.Equal(t, first.PlanID, visit.Reminders[1].PlanID)
	require.Equal(t, "12:00", visit.Reminders[1].Time)
	require.NotEqual(t, second.PlanID, visit.Reminders[0].PlanID)
	// Повторная отправка того же списка без plan_id ничего не пересоздаёт.
	added := visit.Reminders[0].PlanID
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"reminders": []any{reminderAt(futureDate(11), "08:00")}})
	visit = getVisit(t, token, id)
	require.Len(t, visit.Reminders, 1)
	require.Equal(t, added, visit.Reminders[0].PlanID)
	patchVisit(t, http.StatusBadRequest, token, id, map[string]any{"reminders": []any{
		map[string]any{"plan_id": uuid.NewString(), "date": futureDate(11), "time": "08:00"},
	}})

	// «Изменить все» из календаря меняет только момент и не позже визита.
	planPath := "/reminder-plans/" + added + "?tz=UTC"
	once := func(date, timeOfDay string) map[string]any {
		return map[string]any{"frequency_type": "once", "times": []string{timeOfDay}, "start_date": date}
	}
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, planPath, once(futureDate(14), "09:00"), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, planPath, map[string]any{"notes": "x"}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, planPath, map[string]any{"frequency_type": "daily", "times": []string{"09:00"}, "start_date": futureDate(5)}, token)
	expectStatus(t, http.StatusOK, http.MethodPatch, planPath, once(futureDate(6), "09:00"), token)
	visit = getVisit(t, token, id)
	require.Equal(t, futureDate(6), visit.Reminders[0].Date)
	require.Equal(t, futureDate(13), visit.VisitDate)

	// Замена одного напоминания визита недоступна.
	detach := doRequest(t, http.MethodPost, "/reminders/"+getReminderPlan(t, token, added).Reminders[0].ID+"/detach", map[string]any{
		"event": map[string]any{"pet_ids": []string{petID}, "date": "2024-05-01T08:00:00Z", "type": "other", "value": map[string]any{"label": "x"}},
	}, token, map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusConflict, detach.status, "%s", detach.body)

	// Перенос визита раньше напоминания удаляет его, если новый момент не в
	// будущем.
	patchVisit(t, http.StatusNoContent, token, id, map[string]any{"visit_date": futureDate(1)})
	require.Empty(t, getVisit(t, token, id).Reminders)
}

// Отметка напоминания: «выполнено» при наступившем визите отмечает визит и
// возвращает id его факта; иначе напоминание только закрывается.
func TestVetVisit_CompleteFromReminderAndEndpoint(t *testing.T) {
	token, petID := vpSetup(t)
	day := futureDate(10)
	id := createVisit(t, token, petID, map[string]any{
		"visit_date": day, "visit_time": "15:00", "reason": "Чистка зубов",
		"reminders": []any{reminderAt(futureDate(8), "09:00"), reminderAt(futureDate(9), "09:00"), reminderAt(day, "09:00")},
	})
	reminderOf := func(index int) string {
		return getReminderPlan(t, token, getVisit(t, token, id).Reminders[index].PlanID).Reminders[0].ID
	}
	expectStatus(t, http.StatusConflict, http.MethodPost, "/vet-visits/"+id+"/complete?tz=UTC", nil, token)

	// Визит ещё впереди: «выполнено» только закрывает напоминание.
	require.Nil(t, completeReminder(t, token, reminderOf(0), true))
	require.Len(t, getVisit(t, token, id).Reminders, 2)

	// Момент визита наступил, но «не выполнено» — визит ждёт отметки.
	_, err := database.DB.Exec(`UPDATE vet_visit SET visit_date = '2024-03-01' WHERE id = $1`, id)
	require.NoError(t, err)
	require.Nil(t, completeReminder(t, token, reminderOf(0), false))
	visit := getVisit(t, token, id)
	require.Nil(t, visit.CompletedAt)
	require.Len(t, visit.Reminders, 1)

	factID := completeReminder(t, token, reminderOf(0), true)
	require.NotNil(t, factID)
	visit = getVisit(t, token, id)
	require.NotNil(t, visit.CompletedAt)
	require.Equal(t, *factID, *visit.EventID)
	require.Empty(t, visit.Reminders)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, "2024-03-01T15:00:00Z", petFacts(t, token, petID)[0].Date)
	expectStatus(t, http.StatusConflict, http.MethodPost, "/vet-visits/"+id+"/complete?tz=UTC", nil, token)

	// POST complete: ждущий отметки визит.
	waiting := createVisit(t, token, petID, map[string]any{
		"visit_date": futureDate(5), "reason": "Контроль", "reminders": []any{reminderAt(futureDate(4), "09:00")},
	})
	_, err = database.DB.Exec(`UPDATE vet_visit SET visit_date = '2024-04-01' WHERE id = $1`, waiting)
	require.NoError(t, err)
	resp := expectStatus(t, http.StatusOK, http.MethodPost, "/vet-visits/"+waiting+"/complete?tz=UTC", nil, token)
	var completed struct {
		EventID string `json:"event_id"`
	}
	resp.decode(t, &completed)
	require.Equal(t, completed.EventID, *getVisit(t, token, waiting).EventID)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	// Удаление визита мягко удаляет факт, напоминания — жёстко.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/vet-visits/"+waiting, nil, token)
	require.Len(t, petFacts(t, token, petID), 1)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE deleted_at IS NOT NULL`))
	expectStatus(t, http.StatusNotFound, http.MethodDelete, "/vet-visits/"+waiting, nil, token)
}

// Повторный приём и новая болезнь создаются вместе с визитом; повторная
// отправка PATCH из очереди повторов дублей не создаёт.
func TestVetVisit_FollowUpAndNewDisease(t *testing.T) {
	token, petID := vpSetup(t)
	diseaseID := createRecord(t, token, "/pet/"+petID+"/diseases", map[string]any{"name": "Гастрит", "diagnosed_date": "2024-01-01", "status": "active"})
	path := "/pet/" + petID + "/vet-visits?tz=UTC"
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, map[string]any{
		"visit_date": futureDate(5), "reason": "x", "new_disease": map[string]any{"name": "Отит"},
	}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, map[string]any{
		"visit_date": futureDate(5), "visit_time": "10:00", "reason": "x",
		"follow_up": map[string]any{"visit_date": futureDate(5), "visit_time": "10:00"},
	}, token)
	require.Empty(t, listVisits(t, token, petID))

	id := createVisit(t, token, petID, map[string]any{
		"visit_date": "2024-03-01", "reason": "Рвота", "clinic": "Айболит", "disease_ids": []string{diseaseID},
		"new_disease": map[string]any{"name": "Панкреатит"},
		"follow_up": map[string]any{
			"visit_date": futureDate(14), "visit_time": "12:00",
			"reminders": []any{reminderAt(futureDate(13), "12:00")},
		},
	})
	visit := getVisit(t, token, id)
	require.Len(t, visit.DiseaseIDs, 2)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM disease WHERE deleted_at IS NULL`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM disease_state_change h JOIN disease d ON d.id = h.disease_id WHERE d.name = 'Панкреатит' AND h.date = '2024-03-01' AND h.status = 'active'`))

	visits := listVisits(t, token, petID)
	require.Len(t, visits, 2)
	followUp := visits[0]
	require.Equal(t, id, *followUp.PreviousVisitID)
	require.Equal(t, "Рвота", followUp.Reason)
	require.ElementsMatch(t, visit.DiseaseIDs, followUp.DiseaseIDs)
	require.Nil(t, followUp.CompletedAt)
	require.Len(t, followUp.Reminders, 1)

	patch := map[string]any{
		"disease_ids": []string{diseaseID},
		"new_disease": map[string]any{"name": "Колит"},
		"follow_up":   map[string]any{"visit_date": futureDate(30)},
	}
	patchVisit(t, http.StatusNoContent, token, id, patch)
	first := getVisit(t, token, id).DiseaseIDs
	patchVisit(t, http.StatusNoContent, token, id, patch)
	require.ElementsMatch(t, first, getVisit(t, token, id).DiseaseIDs)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM disease WHERE name = 'Колит'`))
	require.Equal(t, 3, countRows(t, `SELECT COUNT(*) FROM vet_visit`))
	// Повторный приём раньше исходного визита.
	patchVisit(t, http.StatusBadRequest, token, id, map[string]any{"follow_up": map[string]any{"visit_date": "2024-02-01"}})

	// Повторный визит остаётся после удаления исходного, но ссылка скрыта.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/vet-visits/"+id, nil, token)
	for _, other := range listVisits(t, token, petID) {
		require.Nil(t, other.PreviousVisitID)
	}
	require.Len(t, listVisits(t, token, petID), 2)
}

// Связываются только неудалённые записи того же питомца; связь с удалённой
// записью не показывается, не теряется при замене и действует снова после
// восстановления.
func TestVetpassportLinks(t *testing.T) {
	token, petID := vpSetup(t)
	otherPet := createPet(t, token, "Мурка")
	disease := func(pet, name string) string {
		return createRecord(t, token, "/pet/"+pet+"/diseases", map[string]any{"name": name, "diagnosed_date": "2024-01-01", "status": "active"})
	}
	own, second, foreign := disease(petID, "Отит"), disease(petID, "Гастрит"), disease(otherPet, "Артрит")
	foreignVisit := createVisit(t, token, otherPet, map[string]any{"visit_date": "2024-02-01", "reason": "x"})

	visitPath := "/pet/" + petID + "/vet-visits?tz=UTC"
	expectStatus(t, http.StatusBadRequest, http.MethodPost, visitPath, map[string]any{"visit_date": "2024-02-01", "reason": "x", "disease_ids": []string{foreign}}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, visitPath, map[string]any{"visit_date": "2024-02-01", "reason": "x", "disease_ids": []string{uuid.NewString()}}, token)
	medicationBodyWith := func(extra map[string]any) map[string]any {
		body := map[string]any{"name": "Капли", "dosage": "1", "as_needed": true}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	medicationPath := "/pet/" + petID + "/medications?tz=UTC"
	expectStatus(t, http.StatusBadRequest, http.MethodPost, medicationPath, medicationBodyWith(map[string]any{"vet_visit_id": foreignVisit}), token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, medicationPath, medicationBodyWith(map[string]any{"disease_ids": []string{foreign}}), token)

	visit := createVisit(t, token, petID, map[string]any{"visit_date": "2024-02-01", "reason": "Уши", "disease_ids": []string{own, second}})
	medication := createMedication(t, token, petID, medicationBodyWith(map[string]any{"disease_ids": []string{own}, "vet_visit_id": visit}))
	require.Equal(t, visit, *getMedication(t, token, medication).VetVisitID)
	require.Equal(t, []string{own}, getMedication(t, token, medication).DiseaseIDs)

	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/diseases/"+own, nil, token)
	require.Equal(t, []string{second}, getVisit(t, token, visit).DiseaseIDs)
	require.Empty(t, getMedication(t, token, medication).DiseaseIDs)
	patchVisit(t, http.StatusNoContent, token, visit, map[string]any{"disease_ids": []string{}})
	require.Empty(t, getVisit(t, token, visit).DiseaseIDs)
	_, err := database.DB.Exec(`UPDATE disease SET deleted_at = NULL WHERE id = $1`, own)
	require.NoError(t, err)
	require.Equal(t, []string{own}, getVisit(t, token, visit).DiseaseIDs)

	medicationItemPath := "/medications/" + medication + "?tz=UTC"
	// Запрос без полей связей их не меняет.
	expectStatus(t, http.StatusNoContent, http.MethodPatch, medicationItemPath, map[string]any{"note": "y"}, token)
	require.Equal(t, visit, *getMedication(t, token, medication).VetVisitID)
	require.Equal(t, []string{own}, getMedication(t, token, medication).DiseaseIDs)
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/vet-visits/"+visit, nil, token)
	require.Nil(t, getMedication(t, token, medication).VetVisitID)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, medicationItemPath, map[string]any{"vet_visit_id": "", "disease_ids": []string{}}, token)
	require.Empty(t, getMedication(t, token, medication).DiseaseIDs)
	_, err = database.DB.Exec(`UPDATE vet_visit SET deleted_at = NULL WHERE id = $1`, visit)
	require.NoError(t, err)
	require.Nil(t, getMedication(t, token, medication).VetVisitID)
}

func TestDisease_StateHistory(t *testing.T) {
	token, petID := vpSetup(t)
	path := "/pet/" + petID + "/diseases"
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, map[string]any{"name": "Артрит", "diagnosed_date": "2024-01-01", "status": "remission"}, token)
	expectStatus(t, http.StatusBadRequest, http.MethodPost, path, map[string]any{"name": "Артрит", "diagnosed_date": "2024-01-01", "status": "active", "resolved_date": "2024-02-01"}, token)

	id := createRecord(t, token, path, map[string]any{
		"name": "Артрит", "diagnosed_date": "2024-01-01", "status": "active", "is_chronic": true,
	})
	type diseaseBody struct {
		Status       string  `json:"status"`
		IsChronic    bool    `json:"is_chronic"`
		ResolvedDate *string `json:"resolved_date"`
		History      []struct {
			Status string `json:"status"`
			Date   string `json:"date"`
		} `json:"history"`
	}
	read := func() diseaseBody {
		resp := expectStatus(t, http.StatusOK, http.MethodGet, "/diseases/"+id, nil, token)
		var body diseaseBody
		resp.decode(t, &body)
		return body
	}
	history := func() []string {
		var result []string
		for _, change := range read().History {
			result = append(result, change.Status+" "+change.Date)
		}
		return result
	}
	require.Equal(t, []string{"active 2024-01-01"}, history())
	require.True(t, read().IsChronic)

	patch := func(status int, body map[string]any) {
		expectStatus(t, status, http.MethodPatch, "/diseases/"+id, body, token)
	}
	patch(http.StatusBadRequest, map[string]any{"status": "remission"})
	patch(http.StatusNoContent, map[string]any{"status": "remission", "status_date": "2024-03-01"})
	patch(http.StatusNoContent, map[string]any{"status": "remission", "status_date": "2024-03-05", "note": "тот же статус"})
	require.Equal(t, []string{"active 2024-01-01", "remission 2024-03-01"}, history())
	patch(http.StatusBadRequest, map[string]any{"is_chronic": false})
	patch(http.StatusNoContent, map[string]any{"status": "cured", "status_date": "2024-04-01", "resolved_date": "2024-04-01"})
	require.Equal(t, "2024-04-01", *read().ResolvedDate)
	patch(http.StatusNoContent, map[string]any{"resolved_date": ""})
	require.Nil(t, read().ResolvedDate)
	patch(http.StatusNoContent, map[string]any{"resolved_date": "2024-04-02"})
	patch(http.StatusNoContent, map[string]any{"status": "active", "status_date": "2024-05-01"})
	require.Nil(t, read().ResolvedDate)
	require.Equal(t, []string{"active 2024-01-01", "remission 2024-03-01", "cured 2024-04-01", "active 2024-05-01"}, history())

	list := expectStatus(t, http.StatusOK, http.MethodGet, path, nil, token)
	require.Contains(t, string(list.body), `"history"`)

	// status_date при создании задаёт дату первой записи.
	other := createRecord(t, token, path, map[string]any{
		"name": "Отит", "diagnosed_date": "2024-01-01", "status": "cured", "resolved_date": "2024-02-01", "status_date": "2024-02-01",
	})
	id = other
	require.Equal(t, []string{"cured 2024-02-01"}, history())
}
