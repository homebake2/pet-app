//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// vetpassportImportBody — перенос связанных записей Ветпаспорта одного
// питомца.
func vetpassportImportBody() map[string]any {
	visitPlan := func(localID string) map[string]any {
		return map[string]any{
			"local_id": localID, "pet_local_ids": []string{"cat"}, "type": "vet_visit",
			"value":          map[string]any{"reason": "Контроль", "visit_date": futureDate(20), "visit_time": "10:00"},
			"frequency_type": "once", "times": []string{"09:00"}, "start_date": futureDate(19), "tz": "UTC",
			"reminders": []map[string]any{{"local_id": "rem-" + localID, "remind_at": futureDate(19) + "T09:00:00Z"}},
		}
	}
	return map[string]any{
		"pets": []map[string]any{{"local_id": "cat", "name": "Барсик", "species": "cat"}},
		"events": []map[string]any{
			{"local_id": "fact", "pet_local_ids": []string{"cat"}, "date": "2024-03-01T00:00:00Z", "has_time": false,
				"type": "vet_visit", "value": map[string]any{"reason": "Уши", "clinic": "Айболит"}},
			{"local_id": "intake", "pet_local_ids": []string{"cat"}, "date": "2024-03-02T08:00:00Z",
				"type": "medication", "value": map[string]any{"name": "Капли"}, "medication_local_id": "med"},
			{"local_id": "buy", "pet_local_ids": []string{"cat"}, "date": "2024-03-02T09:00:00Z",
				"type": "purchase", "value": map[string]any{"category": "medicines", "price": 300}, "medication_local_id": "med"},
		},
		"reminder_plans": []map[string]any{visitPlan("visit-plan")},
		"diseases": []map[string]any{
			{"local_id": "otitis", "pet_local_id": "cat", "name": "Отит", "diagnosed_date": "2024-02-01", "status": "cured",
				"is_chronic": true, "resolved_date": "2024-04-01",
				"history": []map[string]any{
					{"status": "active", "date": "2024-02-01"},
					{"status": "remission", "date": "2024-03-01"},
					{"status": "cured", "date": "2024-04-01"},
				}},
			{"local_id": "gastritis", "pet_local_id": "cat", "name": "Гастрит", "diagnosed_date": "2024-01-01", "status": "active"},
		},
		// Повторный визит стоит в массиве раньше исходного: ссылки разрешаются
		// после вставки всех записей.
		"vet_visits": []map[string]any{
			{"local_id": "follow", "pet_local_id": "cat", "visit_date": futureDate(20), "visit_time": "10:00", "reason": "Контроль",
				"previous_visit_local_id": "first", "reminder_plan_local_ids": []string{"visit-plan"}},
			{"local_id": "first", "pet_local_id": "cat", "visit_date": "2024-03-01", "reason": "Уши", "clinic": "Айболит",
				"cost": 1200, "disease_local_ids": []string{"otitis"}, "completed_at": "2024-03-01T12:00:00Z", "event_local_id": "fact"},
		},
		"medications": []map[string]any{
			{"local_id": "med", "pet_local_id": "cat", "name": "Капли", "dosage": "2 капли", "as_needed": false,
				"start_date": "2024-03-01", "end_date": "2024-03-20", "finished_on": "2024-03-10",
				"stages": []map[string]any{
					{"frequency_type": "daily", "duration_days": 5, "times": []map[string]any{{"time": "08:00", "dose_note": "3 капли"}}},
					{"frequency_type": "specific_days", "weekdays": []int{1, 4}, "times": []map[string]any{{"time": "08:00"}}},
				},
				"disease_local_ids": []string{"otitis", "gastritis"}, "vet_visit_local_id": "first"},
		},
		"vaccinations": []map[string]any{}, "allergies": []map[string]any{},
	}
}

func TestImportLocalData_VetpassportLinksAndNewFields(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	token := tokens.AccessToken

	resp := doRequest(t, http.MethodPost, "/import/local-data", vetpassportImportBody(), token,
		map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	type mapping []struct {
		LocalID string `json:"local_id"`
		ID      string `json:"id"`
	}
	var result struct {
		Pets          mapping `json:"pets"`
		Events        mapping `json:"events"`
		Diseases      mapping `json:"diseases"`
		VetVisits     mapping `json:"vet_visits"`
		Medications   mapping `json:"medications"`
		ReminderPlans mapping `json:"reminder_plans"`
	}
	resp.decode(t, &result)
	byLocal := map[string]string{}
	for _, list := range []mapping{result.Pets, result.Events, result.Diseases, result.VetVisits, result.Medications, result.ReminderPlans} {
		for _, item := range list {
			byLocal[item.LocalID] = item.ID
		}
	}

	first := getVisit(t, token, byLocal["first"])
	require.NotNil(t, first.CompletedAt)
	require.Equal(t, byLocal["fact"], *first.EventID)
	require.Equal(t, 1200.0, *first.Cost)
	require.Equal(t, []string{byLocal["otitis"]}, first.DiseaseIDs)

	follow := getVisit(t, token, byLocal["follow"])
	require.Equal(t, byLocal["first"], *follow.PreviousVisitID)
	require.Equal(t, "10:00", *follow.VisitTime)
	require.Len(t, follow.Reminders, 1)
	require.Equal(t, byLocal["visit-plan"], follow.Reminders[0].PlanID)
	plan := getReminderPlan(t, token, byLocal["visit-plan"])
	require.Equal(t, "vet_visit", plan.Source)
	require.Equal(t, byLocal["follow"], *plan.SourceID)

	medication := getMedication(t, token, byLocal["med"])
	require.Len(t, medication.Stages, 2)
	require.Equal(t, "3 капли", *medication.Stages[0].Times[0].DoseNote)
	require.Equal(t, "2024-03-10", *medication.FinishedOn)
	require.True(t, medication.IsCompleted)
	require.Equal(t, byLocal["first"], *medication.VetVisitID)
	require.ElementsMatch(t, []string{byLocal["otitis"], byLocal["gastritis"]}, medication.DiseaseIDs)
	require.Equal(t, "2024-03-02T08:00:00Z", *medication.LastIntakeAt)
	require.Equal(t, byLocal["med"], *getEvent(t, token, byLocal["intake"]).MedicationID)
	require.Equal(t, byLocal["med"], *getEvent(t, token, byLocal["buy"]).MedicationID)

	disease := expectStatus(t, http.StatusOK, http.MethodGet, "/diseases/"+byLocal["otitis"], nil, token)
	require.Contains(t, string(disease.body), `"history":[{"status":"active","date":"2024-02-01"},{"status":"remission","date":"2024-03-01"},{"status":"cured","date":"2024-04-01"}]`)
	require.Contains(t, string(disease.body), `"resolved_date":"2024-04-01"`)
	other := expectStatus(t, http.StatusOK, http.MethodGet, "/diseases/"+byLocal["gastritis"], nil, token)
	require.Contains(t, string(other.body), `"history":[{"status":"active","date":"2024-01-01"}]`)
}

func TestImportLocalData_VetpassportLinkRulesRejected(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")

	item := func(body map[string]any, collection string, index int) map[string]any {
		return body[collection].([]any)[index].(map[string]any)
	}
	cases := map[string]func(body map[string]any){
		"болезнь визита в никуда": func(b map[string]any) { item(b, "vet_visits", 1)["disease_local_ids"] = []any{"nope"} },
		"предыдущий визит в никуда": func(b map[string]any) {
			item(b, "vet_visits", 0)["previous_visit_local_id"] = "nope"
		},
		"цикл визитов": func(b map[string]any) { item(b, "vet_visits", 1)["previous_visit_local_id"] = "follow" },
		"факт без completed_at": func(b map[string]any) {
			delete(item(b, "vet_visits", 1), "completed_at")
		},
		"факт другого типа": func(b map[string]any) { item(b, "vet_visits", 1)["event_local_id"] = "intake" },
		"напоминания состоявшегося визита": func(b map[string]any) {
			item(b, "vet_visits", 0)["completed_at"] = "2024-03-01T12:00:00Z"
		},
		"настройки визита без визита": func(b map[string]any) { delete(item(b, "vet_visits", 0), "reminder_plan_local_ids") },
		"визит лекарства в никуда":    func(b map[string]any) { item(b, "medications", 0)["vet_visit_local_id"] = "nope" },
		"болезнь лекарства в никуда":  func(b map[string]any) { item(b, "medications", 0)["disease_local_ids"] = []any{"nope"} },
		"лекарство события в никуда":  func(b map[string]any) { item(b, "events", 1)["medication_local_id"] = "nope" },
		"покупка не лекарств": func(b map[string]any) {
			item(b, "events", 2)["value"] = map[string]any{"category": "food", "price": 1}
		},
		"remission у нехронической": func(b map[string]any) {
			item(b, "diseases", 1)["status"] = "remission"
		},
		"этап без длительности": func(b map[string]any) {
			delete(item(b, "medications", 0)["stages"].([]any)[0].(map[string]any), "duration_days")
		},
		"ссылка на запись другого питомца": func(b map[string]any) {
			b["pets"] = append(b["pets"].([]any), map[string]any{"local_id": "dog", "name": "Рекс", "species": "dog"})
			item(b, "diseases", 0)["pet_local_id"] = "dog"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(vetpassportImportBody())
			require.NoError(t, err)
			var body map[string]any
			require.NoError(t, json.Unmarshal(raw, &body))
			mutate(body)

			resp := doUnvalidatedRequest(t, http.MethodPost, "/import/local-data", body, tokens.AccessToken,
				map[string]string{"Idempotency-Key": uuid.NewString()})
			require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)
			require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM pet`), "перенос атомарен")
		})
	}
}
