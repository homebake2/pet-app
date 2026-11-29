//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Вакцинации: события без времени, сведения о вакцине, повтор напоминания,
// массовое создание, отметка «выполнено», «Отложить».

func createVaccinationReturningID(t *testing.T, token, petID string, body map[string]any) string {
	t.Helper()
	resp := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", body, token)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	var created idResponse
	resp.decode(t, &created)
	return created.ID
}

func getVaccination(t *testing.T, token, id string) vaccinationItemBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/vaccinations/"+id, nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var item vaccinationItemBody
	resp.decode(t, &item)
	return item
}

func completeVaccinations(t *testing.T, token string, body map[string]any) apiResponse {
	t.Helper()
	return doRequest(t, http.MethodPost, "/vaccinations/complete?tz=UTC", body, token)
}

type dayItemBody struct {
	ItemType string `json:"item_type"`
	ID       string `json:"id"`
	Date     string `json:"date"`
	HasTime  *bool  `json:"has_time"`
	Type     string `json:"type"`
}

func getDay(t *testing.T, token, date, tz string) []dayItemBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/activities/day?date="+date+"&tz="+tz, nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []dayItemBody `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

// Без administered_time факт создаётся без времени, его календарный день не
// зависит от часового пояса.
func TestVaccinationRework_CreateWithoutTimeMakesDateOnlyFact(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10",
	})
	item := getVaccination(t, tokens.AccessToken, id)
	require.Nil(t, item.AdministeredTime)
	require.Nil(t, item.ScheduledDate)
	require.False(t, item.HasSuccessor)
	require.Equal(t, "none", item.ReminderRepeat)

	events := listPetEvents(t, tokens.AccessToken, petID)
	require.Len(t, events, 1)
	require.Equal(t, "2024-03-10T00:00:00Z", events[0].Date)
	require.False(t, *events[0].HasTime)

	for _, tz := range []string{"UTC", "Pacific/Auckland", "America/Los_Angeles"} {
		items := getDay(t, tokens.AccessToken, "2024-03-10", tz)
		require.Lenf(t, items, 1, tz)
		require.Equal(t, events[0].ID, items[0].ID, tz)
		require.Emptyf(t, getDay(t, tokens.AccessToken, "2024-03-09", tz), tz)
		require.Emptyf(t, getDay(t, tokens.AccessToken, "2024-03-11", tz), tz)
	}

	cal := doRequest(t, http.MethodGet, "/activities/calendar?from=2024-03-09&to=2024-03-11&tz=Pacific/Auckland", nil, tokens.AccessToken)
	require.Equal(t, http.StatusOK, cal.status)
	var calBody struct {
		Items []struct {
			FactCount int `json:"fact_count"`
		} `json:"items"`
	}
	cal.decode(t, &calBody)
	require.Equal(t, []int{0, 1, 0}, []int{calBody.Items[0].FactCount, calBody.Items[1].FactCount, calBody.Items[2].FactCount})
}

// Внутри дня события без времени идут перед событиями со временем.
func TestVaccinationRework_DateOnlyFactsGoFirstInDay(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	timed := createEventReturningID(t, tokens.AccessToken, petID, "2024-03-10T00:30:00Z", "other", map[string]any{"label": "рано"})
	createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{"name": "Rabies", "administered_date": "2024-03-10"})

	items := getDay(t, tokens.AccessToken, "2024-03-10", "UTC")
	require.Len(t, items, 2)
	require.False(t, *items[0].HasTime)
	require.Equal(t, "vaccination", items[0].Type)
	require.Equal(t, timed, items[1].ID)
}

func TestVaccinationRework_CreateWithTimeMakesTimedFact(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	resp := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=Europe/Moscow", map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10", "administered_time": "09:30",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	var created idResponse
	resp.decode(t, &created)

	require.Equal(t, "09:30", *getVaccination(t, tokens.AccessToken, created.ID).AdministeredTime)
	require.Equal(t, "2024-03-10T06:30:00Z", listPetEvents(t, tokens.AccessToken, petID)[0].Date)

	path := "/vaccinations/" + created.ID + "?tz=Europe/Moscow"
	cleared := doRequest(t, http.MethodPatch, path, map[string]any{"administered_time": nil}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, cleared.status, "%s", cleared.body)
	require.Nil(t, getVaccination(t, tokens.AccessToken, created.ID).AdministeredTime)
	require.Equal(t, "2024-03-10T00:00:00Z", listPetEvents(t, tokens.AccessToken, petID)[0].Date)

	timed := doRequest(t, http.MethodPatch, path, map[string]any{"administered_time": "18:00"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, timed.status, "%s", timed.body)
	require.Equal(t, "2024-03-10T15:00:00Z", listPetEvents(t, tokens.AccessToken, petID)[0].Date)

	tomorrow := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	for _, extra := range []map[string]any{{}, {"administered_time": "10:00"}} {
		body := map[string]any{"name": "Rabies", "administered_date": tomorrow}
		for key, value := range extra {
			body[key] = value
		}
		future := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, future.status, "%s", future.body)
	}
}

// has_time не принимается; у события без времени меняется только дата.
func TestVaccinationRework_EventsRejectHasTime(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	post := doUnvalidatedRequest(t, http.MethodPost, "/events", map[string]any{
		"pet_ids": []string{petID}, "date": "2024-01-01T00:00:00Z", "type": "other",
		"value": map[string]any{"label": "x"}, "has_time": false,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, post.status, "%s", post.body)

	createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{"name": "Rabies", "administered_date": "2024-03-10"})
	eventID := listPetEvents(t, tokens.AccessToken, petID)[0].ID

	patchFlag := doUnvalidatedRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"has_time": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, patchFlag.status, "%s", patchFlag.body)
	notMidnight := doRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"date": "2024-03-11T10:00:00Z"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, notMidnight.status, "%s", notMidnight.body)
	ok := doRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"date": "2024-03-11T00:00:00Z"}, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, ok.status, "%s", ok.body)

	got := doRequest(t, http.MethodGet, "/events/"+eventID, nil, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, got.status, "%s", got.body)
	var body struct {
		Date    string `json:"date"`
		HasTime bool   `json:"has_time"`
	}
	got.decode(t, &body)
	require.False(t, body.HasTime)
	require.Equal(t, "2024-03-11T00:00:00Z", body.Date)
}

// Сведения о вакцине: создание, чтение, очистка, лимиты.
func TestVaccinationRework_DetailsRoundTrip(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10",
		"manufacturer": "Nobivac", "batch_number": "A-123", "batch_expires_on": "2026-01-31",
		"clinic": "Добрый вет", "veterinarian": "Иванов И.И.",
	})
	item := getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, "Nobivac", *item.Manufacturer)
	require.Equal(t, "2026-01-31", *item.BatchExpiresOn)

	path := "/vaccinations/" + id + "?tz=UTC"
	patch := doRequest(t, http.MethodPatch, path, map[string]any{
		"manufacturer": nil, "batch_number": "", "batch_expires_on": nil, "clinic": "Другая клиника",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, patch.status, "%s", patch.body)
	item = getVaccination(t, tokens.AccessToken, id)
	require.Nil(t, item.Manufacturer)
	require.Nil(t, item.BatchNumber)
	require.Nil(t, item.BatchExpiresOn)
	require.Equal(t, "Другая клиника", *item.Clinic)
	require.Equal(t, "Иванов И.И.", *item.Veterinarian)

	long := make([]byte, 101)
	for i := range long {
		long[i] = 'x'
	}
	for name, body := range map[string]map[string]any{
		"manufacturer>100": {"manufacturer": string(long)},
		"batch_number>50":  {"batch_number": string(long[:51])},
		"дата":             {"batch_expires_on": "31.01.2026"},
	} {
		resp := doUnvalidatedRequest(t, http.MethodPatch, path, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
		create := map[string]any{"name": "Rabies", "administered_date": "2024-03-10"}
		for k, v := range body {
			create[k] = v
		}
		resp = doUnvalidatedRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", create, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
}

// Время напоминания по умолчанию 09:00, повтор хранится в настройках; повтор
// без напоминания — 400; PATCH /reminder-plans повтор не принимает.
func TestVaccinationRework_ReminderTimeAndRepeat(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	defaultID := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(map[string]any{"add_reminder": true}))
	item := getVaccination(t, tokens.AccessToken, defaultID)
	require.Equal(t, "09:00", *item.ReminderTime)
	require.Equal(t, "none", item.ReminderRepeat)

	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Distemper", "scheduled_date": futureDate(40), "add_reminder": true,
		"reminder_time": "07:45", "reminder_repeat": "every_2_days",
	})
	item = getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, "every_2_days", item.ReminderRepeat)

	repeats := 0
	for _, it := range listUpcoming(t, tokens.AccessToken) {
		if it.PlanID == *item.ReminderPlanID && it.RepeatIndex > 0 {
			repeats++
			require.Equal(t, 2*it.RepeatIndex, daysBetween(t, futureDate(40), it.RemindAt[:10]))
			require.Equal(t, "07:45:00Z", it.RemindAt[11:])
		}
	}
	require.Equal(t, 14, repeats)
	require.Empty(t, getDay(t, tokens.AccessToken, futureDate(42), "UTC"))

	path := "/vaccinations/" + id + "?tz=UTC"
	for _, repeat := range []string{"daily", "none"} {
		resp := doRequest(t, http.MethodPatch, path, map[string]any{"reminder_repeat": repeat}, tokens.AccessToken)
		require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
		require.Equal(t, repeat, getVaccination(t, tokens.AccessToken, id).ReminderRepeat)
	}

	moveTime := doRequest(t, http.MethodPatch, path, map[string]any{"reminder_time": "20:15"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, moveTime.status, "%s", moveTime.body)
	require.Equal(t, futureDate(40)+"T20:15:00Z", getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID).Reminders[0].RemindAt)

	noReminder := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(nil))
	badPatch := doRequest(t, http.MethodPatch, "/vaccinations/"+noReminder+"?tz=UTC", map[string]any{"reminder_repeat": "daily"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, badPatch.status, "%s", badPatch.body)
	create := doRequest(t, http.MethodPatch, "/vaccinations/"+noReminder+"?tz=UTC", map[string]any{
		"add_reminder": true, "reminder_repeat": "every_3_days",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, create.status, "%s", create.body)
	require.Equal(t, "every_3_days", getVaccination(t, tokens.AccessToken, noReminder).ReminderRepeat)

	invalid := doUnvalidatedRequest(t, http.MethodPatch, path, map[string]any{"reminder_repeat": "weekly"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, invalid.status, "%s", invalid.body)
	reject := doUnvalidatedRequest(t, http.MethodPatch, "/reminder-plans/"+*item.ReminderPlanID+"?tz=UTC", map[string]any{
		"frequency_type": "once", "times": []string{"10:00"}, "start_date": futureDate(41), "repeat_interval_days": 2,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, reject.status, "%s", reject.body)
}

type upcomingItemBody struct {
	ID          string `json:"id"`
	PlanID      string `json:"plan_id"`
	RemindAt    string `json:"remind_at"`
	RepeatIndex int    `json:"repeat_index"`
}

func listUpcoming(t *testing.T, token string) []upcomingItemBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/reminders/upcoming", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		Items []upcomingItemBody `json:"items"`
	}
	resp.decode(t, &body)
	return body.Items
}

func daysBetween(t *testing.T, from, to string) int {
	t.Helper()
	a, err := time.Parse("2006-01-02", from)
	require.NoError(t, err)
	b, err := time.Parse("2006-01-02", to)
	require.NoError(t, err)
	return int(b.Sub(a).Hours() / 24)
}

// Наступившее напоминание с повтором: остаются будущие повторы; после отметки
// прививки их нет. Напоминание на плановую дату отмечается только прививкой,
// «не выполнено» прививку не меняет.
func TestVaccinationRework_RepeatsContinueAfterReminderDue(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "scheduled_date": futureDate(5), "add_reminder": true, "reminder_repeat": "daily",
	})
	item := getVaccination(t, tokens.AccessToken, id)
	reminderID := getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID).Reminders[0].ID
	pastReminder(t, reminderID)

	upcoming := listUpcoming(t, tokens.AccessToken)
	require.NotEmpty(t, upcoming)
	for _, it := range upcoming {
		require.Equal(t, reminderID, it.ID)
		require.Greater(t, it.RepeatIndex, 0)
	}

	path := "/reminders/" + reminderID + "/complete"
	done := doRequest(t, http.MethodPost, path, map[string]any{"done": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, done.status, "%s", done.body)

	marked := completeVaccinations(t, tokens.AccessToken, map[string]any{"ids": []string{id}, "performed_date": futureDate(0)})
	require.Equalf(t, http.StatusOK, marked.status, "%s", marked.body)
	require.Empty(t, listUpcoming(t, tokens.AccessToken))

	other := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(map[string]any{"add_reminder": true}))
	skippedPlan := *getVaccination(t, tokens.AccessToken, other).ReminderPlanID
	skippedReminder := getReminderPlan(t, tokens.AccessToken, skippedPlan).Reminders[0].ID
	pastReminder(t, skippedReminder)
	skipped := doRequest(t, http.MethodPost, "/reminders/"+skippedReminder+"/complete", map[string]any{"done": false}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, skipped.status, "%s", skipped.body)
	require.Nil(t, getVaccination(t, tokens.AccessToken, other).AdministeredDate)
}

// Отметка: дата и время факта по поясу запроса, снятие напоминаний; повтор —
// 409; будущая дата — 400; одна из записей негодна — не меняется ничего.
func TestVaccinationRework_CompleteEndpoint(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	second := createPet(t, tokens.AccessToken, "Мурка")
	id, _ := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	other := createVaccinationReturningID(t, tokens.AccessToken, second, plannedRequest(nil))
	body := func(ids ...string) map[string]any {
		return map[string]any{"ids": ids, "performed_date": "2024-04-01", "performed_time": "10:30"}
	}

	future := completeVaccinations(t, tokens.AccessToken, map[string]any{"ids": []string{id}, "performed_date": futureDate(3)})
	require.Equalf(t, http.StatusBadRequest, future.status, "%s", future.body)
	unknown := completeVaccinations(t, tokens.AccessToken, body(uuid.NewString()))
	require.Equalf(t, http.StatusNotFound, unknown.status, "%s", unknown.body)
	noTz := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/complete", body(id), tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, noTz.status, "%s", noTz.body)
	samePet := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(nil))
	twoOfPet := completeVaccinations(t, tokens.AccessToken, body(id, samePet))
	require.Equalf(t, http.StatusBadRequest, twoOfPet.status, "%s", twoOfPet.body)

	done := createVaccinationReturningID(t, tokens.AccessToken, second, map[string]any{"name": "Plague", "administered_date": "2024-01-01"})
	atomic := completeVaccinations(t, tokens.AccessToken, body(id, done))
	require.Equalf(t, http.StatusConflict, atomic.status, "%s", atomic.body)
	require.Nil(t, getVaccination(t, tokens.AccessToken, id).AdministeredDate)

	resp := doRequest(t, http.MethodPost, "/vaccinations/complete?tz=Europe/Moscow", body(id, other), tokens.AccessToken)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	item := getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, "2024-04-01", *item.AdministeredDate)
	require.Equal(t, futureDate(30), *item.ScheduledDate, "плановая дата сохраняется")
	require.Nil(t, item.ReminderPlanID)
	require.Empty(t, item.ExtraReminders)
	require.Equal(t, "2024-04-01", *getVaccination(t, tokens.AccessToken, other).AdministeredDate)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE id = $1 AND has_time AND date_time = '2024-04-01T07:30:00Z'`, *item.AdministeredEventID))

	again := completeVaccinations(t, tokens.AccessToken, body(id))
	require.Equalf(t, http.StatusConflict, again.status, "%s", again.body)
}

// Отмена отметки недоступна записи, созданной сделанной, и когда следующая уже
// сделана.
func TestVaccinationRework_UncompleteRestrictions(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	uncomplete := func(id string) apiResponse {
		return doRequest(t, http.MethodPost, "/vaccinations/"+id+"/uncomplete?tz=UTC", nil, tokens.AccessToken)
	}

	direct := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{"name": "Rabies", "administered_date": "2024-01-01"})
	require.Equal(t, http.StatusConflict, uncomplete(direct).status)

	planned := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(nil))
	require.Equal(t, http.StatusConflict, uncomplete(planned).status)
	marked := completeVaccinations(t, tokens.AccessToken, map[string]any{"ids": []string{planned}, "performed_date": futureDate(0), "next_date": futureDate(365)})
	require.Equalf(t, http.StatusOK, marked.status, "%s", marked.body)
	next := listVaccinations(t, tokens.AccessToken, petID)[0].ID
	marked = completeVaccinations(t, tokens.AccessToken, map[string]any{"ids": []string{next}, "performed_date": futureDate(0)})
	require.Equalf(t, http.StatusOK, marked.status, "%s", marked.body)
	require.Equal(t, http.StatusConflict, uncomplete(planned).status)
}

// Роль view не может отметить прививку или отменить отметку.
func TestVaccinationRework_CompleteRoles(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Анна")
	viewer := newAccessUser(t, "Борис")
	petID := createPet(t, owner.token, "Барсик")
	grantAccess(t, owner, viewer, petID, "view")
	id := createVaccinationReturningID(t, owner.token, petID, plannedRequest(nil))

	forbidden := completeVaccinations(t, viewer.token, map[string]any{"ids": []string{id}, "performed_date": "2024-04-01"})
	require.Equalf(t, http.StatusForbidden, forbidden.status, "%s", forbidden.body)
	undo := doRequest(t, http.MethodPost, "/vaccinations/"+id+"/uncomplete?tz=UTC", nil, viewer.token)
	require.Equalf(t, http.StatusForbidden, undo.status, "%s", undo.body)
	require.Equal(t, http.StatusOK, doRequest(t, http.MethodGet, "/vaccinations/"+id, nil, viewer.token).status)
}

// Цепочка: связь ставит сервер по next_date; вторая следующая — 409; удаление
// без delete_planned_next оставляет следующую без связи.
func TestVaccinationRework_Chain(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	done := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{"name": "Rabies", "administered_date": "2024-01-01"})
	path := "/vaccinations/" + done + "?tz=UTC"
	plan := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(300), "add_reminder": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, plan.status, "%s", plan.body)
	require.True(t, getVaccination(t, tokens.AccessToken, done).HasSuccessor)

	again := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(300)}, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, again.status, "%s", again.body)

	next := listVaccinations(t, tokens.AccessToken, petID)[0]
	require.Equal(t, done, *next.PreviousID)
	require.NotNil(t, next.ReminderPlanID)

	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/vaccinations/"+done, nil, tokens.AccessToken).status)
	require.Nil(t, getVaccination(t, tokens.AccessToken, next.ID).PreviousID)
}

// Массовое создание: самостоятельные записи, общий batch_id, идемпотентность.
func TestVaccinationRework_BulkCreate(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Анна")
	petA := createPet(t, owner.token, "Барсик")
	petB := createPet(t, owner.token, "Мурзик")
	pets := func(ids ...string) []map[string]any {
		result := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			result = append(result, map[string]any{"pet_id": id})
		}
		return result
	}
	body := map[string]any{
		"pets": pets(petA, petB), "name": "Rabies", "administered_date": "2024-03-10",
		"next_date": futureDate(30), "add_reminder": true, "reminder_repeat": "daily",
		"extra_reminders": []map[string]any{extraReminder(futureDate(10), "08:00")},
		"manufacturer":    "Nobivac",
	}
	key := map[string]string{"Idempotency-Key": uuid.NewString()}
	resp := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", body, owner.token, key)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	type bulkItem struct {
		PetID string `json:"pet_id"`
		ID    string `json:"id"`
		Next  *struct {
			ID string `json:"id"`
		} `json:"next"`
	}
	var created struct {
		Items []bulkItem `json:"items"`
	}
	resp.decode(t, &created)
	require.Len(t, created.Items, 2)
	require.Equal(t, petA, created.Items[0].PetID)
	require.NotNil(t, created.Items[0].Next)

	require.Equal(t, 4, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM event WHERE type = 'vaccination'`))
	require.Equal(t, 4, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	first := getVaccination(t, owner.token, created.Items[0].Next.ID)
	second := getVaccination(t, owner.token, created.Items[1].Next.ID)
	require.Equal(t, *first.BatchID, *second.BatchID)
	require.Equal(t, "daily", first.ReminderRepeat)
	require.Equal(t, "Nobivac", *getVaccination(t, owner.token, created.Items[0].ID).Manufacturer)

	replay := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", body, owner.token, key)
	require.Equalf(t, http.StatusCreated, replay.status, "%s", replay.body)
	var replayed struct {
		Items []bulkItem `json:"items"`
	}
	replay.decode(t, &replayed)
	require.Equal(t, created.Items[0].ID, replayed.Items[0].ID)
	require.Equal(t, 4, countRows(t, `SELECT COUNT(*) FROM vaccination`))

	for name, ids := range map[string][]string{"пустой": {}, "повтор": {petA, petA}, "не uuid": {"nope"}} {
		r := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
			"pets": pets(ids...), "name": "X", "administered_date": "2024-03-10",
		}, owner.token)
		require.Equalf(t, http.StatusBadRequest, r.status, "%s: %s", name, r.body)
	}
}

// Массовое создание атомарно: чужой питомец — 404, view — 403, момент
// напоминания в прошлом — 400.
func TestVaccinationRework_BulkAtomicityAndAccess(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Анна")
	stranger := newAccessUser(t, "Борис")
	petA := createPet(t, owner.token, "Барсик")
	petForeign := createPet(t, stranger.token, "Чужой")
	petView := createPet(t, stranger.token, "Только чтение")
	grantAccess(t, stranger, owner, petView, "view")
	petFull := createPet(t, stranger.token, "Полный")
	grantAccess(t, stranger, owner, petFull, "full")

	post := func(scheduled string, ids ...string) apiResponse {
		pets := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			pets = append(pets, map[string]any{"pet_id": id})
		}
		return doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
			"pets": pets, "name": "Rabies", "scheduled_date": scheduled, "add_reminder": true,
		}, owner.token)
	}
	nothing := func() {
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM vaccination`))
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	}

	require.Equal(t, http.StatusNotFound, post(futureDate(30), petA, petForeign).status)
	require.Equal(t, http.StatusForbidden, post(futureDate(30), petA, petView).status)
	require.Equal(t, http.StatusNotFound, post(futureDate(30), petView, petForeign).status)
	require.Equal(t, http.StatusBadRequest, post("2024-04-01", petA, petFull).status)
	nothing()

	petGone := createPet(t, owner.token, "Удалён")
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/pet/"+petGone, nil, owner.token).status)
	require.Equal(t, http.StatusNotFound, post(futureDate(30), petA, petGone).status)
	nothing()

	ok := post(futureDate(30), petA, petFull)
	require.Equalf(t, http.StatusCreated, ok.status, "%s", ok.body)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination`))
}

// «Отложить»: shift_extra_reminders сдвигает дополнительные на то же число
// дней; не в будущем — удаляются.
func TestVaccinationRework_ShiftExtraReminders(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, _ := createVaccinationWithExtras(t, tokens.AccessToken, petID) // +30, extras +10 08:00 и +20 09:00
	path := "/vaccinations/" + id + "?tz=UTC"

	plain := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(32)}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, plain.status, "%s", plain.body)
	require.Equal(t, futureDate(10), getVaccination(t, tokens.AccessToken, id).ExtraReminders[0].Date)

	for name, body := range map[string]map[string]any{
		"без смены даты": {"shift_extra_reminders": true},
		"та же дата":     {"scheduled_date": futureDate(32), "shift_extra_reminders": true},
		"вместе с extras": {"scheduled_date": futureDate(35), "shift_extra_reminders": true,
			"extra_reminders": []map[string]any{extraReminder(futureDate(11), "08:00")}},
	} {
		resp := doRequest(t, http.MethodPatch, path, body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}

	shift := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(37), "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, shift.status, "%s", shift.body)
	item := getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, futureDate(15), item.ExtraReminders[0].Date)
	require.Equal(t, "08:00", item.ExtraReminders[0].Time)
	require.Equal(t, futureDate(25), item.ExtraReminders[1].Date)
	assertExtrasVaccinationDate(t, tokens.AccessToken, item, "Rabies", futureDate(37))
	require.Equal(t, futureDate(37)+"T10:00:00Z", getReminderPlan(t, tokens.AccessToken, *item.ReminderPlanID).Reminders[0].RemindAt)

	back := doRequest(t, http.MethodPatch, path, map[string]any{"scheduled_date": futureDate(15), "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, back.status, "%s", back.body)
	item = getVaccination(t, tokens.AccessToken, id)
	require.Len(t, item.ExtraReminders, 1)
	require.Equal(t, futureDate(3), item.ExtraReminders[0].Date)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

// Дата дополнительного, равная плановой, допустима при различных моментах.
func TestVaccinationRework_ExtraOnScheduledDate(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id := createVaccinationReturningID(t, tokens.AccessToken, petID, plannedRequest(map[string]any{
		"add_reminder": true, "reminder_time": "10:00",
		"extra_reminders": []map[string]any{extraReminder(futureDate(30), "08:00")},
	}))
	require.Len(t, getVaccination(t, tokens.AccessToken, id).ExtraReminders, 1)

	for _, extra := range []map[string]any{extraReminder(futureDate(30), "10:00"), extraReminder(futureDate(31), "08:00")} {
		resp := doRequest(t, http.MethodPatch, "/vaccinations/"+id+"?tz=UTC", map[string]any{
			"extra_reminders": []map[string]any{extra},
		}, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)
	}
}
