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

// Доработка «Вакцинаций»: время введения опционально (события без времени),
// сведения о вакцине, повтор напоминания, связанные вакцинации, массовое
// создание, отметка «выполнено», «Отложить» (shift_extra_reminders).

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

// Создание без administered_time: время не указано, факт создаётся без
// времени (has_time = false, дата YYYY-MM-DDT00:00:00Z), календарный день
// факта не зависит от часового пояса, внутри дня такой факт идёт первым.
func TestVaccinationRework_CreateWithoutTimeMakesDateOnlyFact(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10",
	})
	item := getVaccination(t, tokens.AccessToken, id)
	require.Nil(t, item.AdministeredTime)
	require.False(t, item.HasSuccessor)
	require.Equal(t, "none", item.NextReminderRepeat)

	events := listPetEvents(t, tokens.AccessToken, petID)
	require.Len(t, events, 1)
	require.Equal(t, "2024-03-10T00:00:00Z", events[0].Date)
	require.NotNil(t, events[0].HasTime)
	require.False(t, *events[0].HasTime)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE NOT has_time`))

	// Тот же день в любом поясе клиента.
	for _, tz := range []string{"UTC", "Pacific/Auckland", "America/Los_Angeles"} {
		items := getDay(t, tokens.AccessToken, "2024-03-10", tz)
		require.Lenf(t, items, 1, tz)
		require.Equal(t, id0(events), items[0].ID, tz)
		require.NotNil(t, items[0].HasTime)
		require.False(t, *items[0].HasTime)
		require.Emptyf(t, getDay(t, tokens.AccessToken, "2024-03-09", tz), tz)
		require.Emptyf(t, getDay(t, tokens.AccessToken, "2024-03-11", tz), tz)
	}

	// В календаре месяца событие учтено в своём дне.
	cal := doRequest(t, http.MethodGet, "/activities/calendar?from=2024-03-09&to=2024-03-11&tz=Pacific/Auckland", nil, tokens.AccessToken)
	require.Equal(t, http.StatusOK, cal.status)
	var calBody struct {
		Items []struct {
			Date      string `json:"date"`
			FactCount int    `json:"fact_count"`
		} `json:"items"`
	}
	cal.decode(t, &calBody)
	require.Equal(t, []int{0, 1, 0}, []int{calBody.Items[0].FactCount, calBody.Items[1].FactCount, calBody.Items[2].FactCount})

	// GET /activities (по питомцу) группирует его в день даты.
	acts := doRequest(t, http.MethodGet, "/activities?pet_id="+petID+"&from=2024-03-09&to=2024-03-11&tz=America/Los_Angeles", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, acts.status, "%s", acts.body)
	var actsBody struct {
		Items []struct {
			Date   string `json:"date"`
			Events []struct {
				ID string `json:"id"`
			} `json:"events"`
		} `json:"items"`
	}
	acts.decode(t, &actsBody)
	require.Len(t, actsBody.Items[1].Events, 1)
	require.Equal(t, "2024-03-10", actsBody.Items[1].Date)
}

func id0(events []petEventItem) string { return events[0].ID }

// Внутри календарного дня события без времени идут перед событиями со
// временем (в том числе перед напоминаниями), между собой — по id.
func TestVaccinationRework_DateOnlyFactsGoFirstInDay(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	timed := createEventReturningID(t, tokens.AccessToken, petID, "2024-03-10T00:30:00Z", "other", map[string]any{"label": "рано"})
	dateOnlyVac := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10",
	})
	require.NotEmpty(t, dateOnlyVac)

	items := getDay(t, tokens.AccessToken, "2024-03-10", "UTC")
	require.Len(t, items, 2)
	require.NotNil(t, items[0].HasTime)
	require.False(t, *items[0].HasTime)
	require.Equal(t, "vaccination", items[0].Type)
	require.Equal(t, timed, items[1].ID)
	require.NotNil(t, items[1].HasTime)
	require.True(t, *items[1].HasTime)
}

// Факт вакцинации с administered_time — со временем (has_time = true).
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

	item := getVaccination(t, tokens.AccessToken, created.ID)
	require.NotNil(t, item.AdministeredTime)
	require.Equal(t, "09:30", *item.AdministeredTime)
	events := listPetEvents(t, tokens.AccessToken, petID)
	require.Equal(t, "2024-03-10T06:30:00Z", events[0].Date)
	require.Nil(t, events[0].HasTime)

	// PATCH administered_time: null — время не указано, факт без времени;
	// затем снова со временем.
	path := "/vaccinations/" + created.ID + "?tz=Europe/Moscow"
	cleared := doRequest(t, http.MethodPatch, path, map[string]any{"administered_time": nil}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, cleared.status, "%s", cleared.body)
	require.Nil(t, getVaccination(t, tokens.AccessToken, created.ID).AdministeredTime)
	events = listPetEvents(t, tokens.AccessToken, petID)
	require.Equal(t, "2024-03-10T00:00:00Z", events[0].Date)
	require.NotNil(t, events[0].HasTime)
	require.False(t, *events[0].HasTime)

	timed := doRequest(t, http.MethodPatch, path, map[string]any{"administered_time": "18:00"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, timed.status, "%s", timed.body)
	events = listPetEvents(t, tokens.AccessToken, petID)
	require.Equal(t, "2024-03-10T15:00:00Z", events[0].Date)
	require.Nil(t, events[0].HasTime)

	// Дата без времени в будущем — 400; время в будущем — тоже.
	tomorrow := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	future := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "Rabies", "administered_date": tomorrow,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, future.status, "%s", future.body)
	futureTimed := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "Rabies", "administered_date": tomorrow, "administered_time": "10:00",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, futureTimed.status, "%s", futureTimed.body)
}

// POST /events и PATCH /events/{id} не принимают has_time (400); у события
// без времени PATCH меняет только дату (календарная дата, иначе 400), а
// признак сохраняется.
func TestVaccinationRework_EventsRejectHasTime(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	post := doUnvalidatedRequest(t, http.MethodPost, "/events", map[string]any{
		"pet_ids": []string{petID}, "date": "2024-01-01T00:00:00Z", "type": "other",
		"value": map[string]any{"label": "x"}, "has_time": false,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, post.status, "%s", post.body)

	vacID := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10",
	})
	require.NotEmpty(t, vacID)
	eventID := listPetEvents(t, tokens.AccessToken, petID)[0].ID

	patchFlag := doUnvalidatedRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"has_time": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, patchFlag.status, "%s", patchFlag.body)

	notMidnight := doRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"date": "2024-03-11T10:00:00Z"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, notMidnight.status, "%s", notMidnight.body)

	ok := doRequest(t, http.MethodPatch, "/events/"+eventID, map[string]any{"date": "2024-03-11T00:00:00Z"}, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, ok.status, "%s", ok.body)
	events := listPetEvents(t, tokens.AccessToken, petID)
	require.Equal(t, "2024-03-11T00:00:00Z", events[0].Date)
	require.NotNil(t, events[0].HasTime)
	require.False(t, *events[0].HasTime)

	// GET /events/{id} отдаёт has_time.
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

// Сведения о вакцине: создание, чтение, очистка null/пустой строкой, лимиты.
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
	require.Equal(t, "A-123", *item.BatchNumber)
	require.Equal(t, "2026-01-31", *item.BatchExpiresOn)
	require.Equal(t, "Добрый вет", *item.Clinic)
	require.Equal(t, "Иванов И.И.", *item.Veterinarian)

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
		"clinic>100":       {"clinic": string(long)},
		"veterinarian>100": {"veterinarian": string(long)},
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

// Время напоминания по умолчанию — 09:00, повтор хранится в настройках
// напоминания; повтор без напоминания — 400; PATCH /reminder-plans повтор не
// принимает.
func TestVaccinationRework_ReminderTimeAndRepeat(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	defaultID := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10", "next_date": futureDate(30), "add_reminder_on_next": true,
	})
	item := getVaccination(t, tokens.AccessToken, defaultID)
	require.Equal(t, "09:00", *item.NextReminderTime)
	require.Equal(t, "none", item.NextReminderRepeat)
	plan := getReminderPlan(t, tokens.AccessToken, *item.NextPlanID)
	require.Equal(t, futureDate(30)+"T09:00:00Z", plan.Reminders[0].RemindAt)

	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Distemper", "administered_date": "2024-03-10", "next_date": futureDate(40), "add_reminder_on_next": true,
		"next_reminder_time": "07:45", "next_reminder_repeat": "every_2_days",
	})
	item = getVaccination(t, tokens.AccessToken, id)
	require.Equal(t, "07:45", *item.NextReminderTime)
	require.Equal(t, "every_2_days", item.NextReminderRepeat)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE id = $1 AND repeat_interval_days = 2`, *item.NextPlanID))

	// Повторы приходят в GET /reminders/upcoming (до 14), повторы не показываются в календаре.
	upcoming := listUpcoming(t, tokens.AccessToken)
	repeats := 0
	for _, it := range upcoming {
		if it.PlanID == *item.NextPlanID && it.RepeatIndex > 0 {
			repeats++
			require.Equal(t, 2*it.RepeatIndex, daysBetween(t, futureDate(40), it.RemindAt[:10]))
			require.Equal(t, "07:45:00Z", it.RemindAt[11:])
		}
	}
	require.Equal(t, 14, repeats)
	require.Empty(t, getDay(t, tokens.AccessToken, futureDate(42), "UTC"))

	// Смена повтора и снятие.
	path := "/vaccinations/" + id + "?tz=UTC"
	daily := doRequest(t, http.MethodPatch, path, map[string]any{"next_reminder_repeat": "daily"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, daily.status, "%s", daily.body)
	require.Equal(t, "daily", getVaccination(t, tokens.AccessToken, id).NextReminderRepeat)
	none := doRequest(t, http.MethodPatch, path, map[string]any{"next_reminder_repeat": "none"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, none.status, "%s", none.body)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE id = $1 AND repeat_interval_days IS NULL`, *item.NextPlanID))

	// Время напоминания меняется отдельно и переносит напоминание.
	moveTime := doRequest(t, http.MethodPatch, path, map[string]any{"next_reminder_time": "20:15"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, moveTime.status, "%s", moveTime.body)
	require.Equal(t, "20:15", *getVaccination(t, tokens.AccessToken, id).NextReminderTime)
	require.Equal(t, futureDate(40)+"T20:15:00Z", getReminderPlan(t, tokens.AccessToken, *item.NextPlanID).Reminders[0].RemindAt)

	// Повтор без напоминания на следующую дату — 400 (создание и PATCH).
	noReminder := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Plague", "administered_date": "2024-03-10", "next_date": futureDate(50),
	})
	badCreate := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "Plague", "administered_date": "2024-03-10", "next_date": futureDate(50), "next_reminder_repeat": "daily",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, badCreate.status, "%s", badCreate.body)
	badPatch := doRequest(t, http.MethodPatch, "/vaccinations/"+noReminder+"?tz=UTC", map[string]any{"next_reminder_repeat": "daily"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, badPatch.status, "%s", badPatch.body)
	// none без напоминания допустим.
	okNone := doRequest(t, http.MethodPatch, "/vaccinations/"+noReminder+"?tz=UTC", map[string]any{"next_reminder_repeat": "none"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, okNone.status, "%s", okNone.body)
	// Повтор вместе с созданием напоминания в PATCH.
	create := doRequest(t, http.MethodPatch, "/vaccinations/"+noReminder+"?tz=UTC", map[string]any{
		"add_reminder_on_next": true, "next_reminder_repeat": "every_3_days",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, create.status, "%s", create.body)
	require.Equal(t, "every_3_days", getVaccination(t, tokens.AccessToken, noReminder).NextReminderRepeat)

	// Недопустимое значение — 400.
	invalid := doUnvalidatedRequest(t, http.MethodPatch, path, map[string]any{"next_reminder_repeat": "weekly"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, invalid.status, "%s", invalid.body)

	// PATCH /reminder-plans повтор не принимает.
	reject := doUnvalidatedRequest(t, http.MethodPatch, "/reminder-plans/"+*item.NextPlanID+"?tz=UTC", map[string]any{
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

// Наступившее, но не закрытое напоминание с повтором: в upcoming остаются
// только его будущие повторы; после отметки «выполнено» повторов нет.
func TestVaccinationRework_RepeatsContinueAfterReminderDue(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10", "next_date": futureDate(5), "add_reminder_on_next": true,
		"next_reminder_repeat": "daily",
	})
	item := getVaccination(t, tokens.AccessToken, id)
	plan := getReminderPlan(t, tokens.AccessToken, *item.NextPlanID)
	reminderID := plan.Reminders[0].ID
	pastReminder(t, reminderID)

	upcoming := listUpcoming(t, tokens.AccessToken)
	require.NotEmpty(t, upcoming)
	for _, it := range upcoming {
		require.Equal(t, reminderID, it.ID)
		require.Greater(t, it.RepeatIndex, 0)
		require.Greater(t, it.RemindAt, time.Now().UTC().Format(time.RFC3339))
	}
	require.LessOrEqual(t, len(upcoming), 14)

	done := doRequest(t, http.MethodPost, "/reminders/"+reminderID+"/complete", map[string]any{"done": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, done.status, "%s", done.body)
	require.Empty(t, listUpcoming(t, tokens.AccessToken))
}

// Отметка «выполнено» напоминания в календаре с performed_date/performed_time:
// факт на указанный момент (без времени — has_time = false), completed_on
// вакцинации — дата выполнения; валидации.
func TestVaccinationRework_ReminderCompleteWithPerformedDate(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	mk := func(name string) (vaccinationID, reminderID string) {
		id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
			"name": name, "administered_date": "2024-03-10", "next_date": futureDate(5), "add_reminder_on_next": true,
		})
		item := getVaccination(t, tokens.AccessToken, id)
		reminder := getReminderPlan(t, tokens.AccessToken, *item.NextPlanID).Reminders[0].ID
		pastReminder(t, reminder)
		return id, reminder
	}

	vacA, remA := mk("A")
	bad := map[string]map[string]any{
		"performed_time без date":       {"done": true, "performed_time": "10:00"},
		"performed_date при done=false": {"done": false, "performed_date": "2024-04-01"},
		"будущая дата":                  {"done": true, "performed_date": futureDate(3)},
	}
	for name, body := range bad {
		resp := doUnvalidatedRequest(t, http.MethodPost, "/reminders/"+remA+"/complete", body, tokens.AccessToken)
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
	ok := doRequest(t, http.MethodPost, "/reminders/"+remA+"/complete", map[string]any{"done": true, "performed_date": "2024-04-01"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, ok.status, "%s", ok.body)
	item := getVaccination(t, tokens.AccessToken, vacA)
	require.NotNil(t, item.CompletedOn)
	require.Equal(t, "2024-04-01", *item.CompletedOn)
	require.Nil(t, item.NextDate)
	var hasTime bool
	require.NoError(t, database.DB.QueryRow(`SELECT has_time FROM event WHERE type = 'vaccination' AND date_time = '2024-04-01T00:00:00Z'`).Scan(&hasTime))
	require.False(t, hasTime)

	vacB, remB := mk("B")
	withTime := doRequest(t, http.MethodPost, "/reminders/"+remB+"/complete", map[string]any{
		"done": true, "performed_date": "2024-04-02", "performed_time": "13:15",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, withTime.status, "%s", withTime.body)
	require.Equal(t, "2024-04-02", *getVaccination(t, tokens.AccessToken, vacB).CompletedOn)
	require.NoError(t, database.DB.QueryRow(`SELECT has_time FROM event WHERE type = 'vaccination' AND date_time = '2024-04-02T13:15:00Z'`).Scan(&hasTime))
	require.True(t, hasTime)

	// Без performed_date — момент напоминания, completed_on — его дата.
	vacC, remC := mk("C")
	plain := doRequest(t, http.MethodPost, "/reminders/"+remC+"/complete", map[string]any{"done": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, plain.status, "%s", plain.body)
	require.NotNil(t, getVaccination(t, tokens.AccessToken, vacC).CompletedOn)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE type = 'vaccination' AND has_time AND (value ->> 'name') = 'C'`))
}

// POST /vaccinations/{id}/complete: факт, завершение, очистка напоминаний;
// повтор — 409; будущая дата — 400; нет next_date — 409.
func TestVaccinationRework_CompleteEndpoint(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, item := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	require.Equal(t, 3, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	path := "/vaccinations/" + id + "/complete?tz=Europe/Moscow"

	future := doRequest(t, http.MethodPost, path, map[string]any{"performed_date": futureDate(3)}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, future.status, "%s", future.body)
	unknown := doRequest(t, http.MethodPost, "/vaccinations/"+uuid.NewString()+"/complete?tz=UTC", map[string]any{"performed_date": "2024-04-01"}, tokens.AccessToken)
	require.Equalf(t, http.StatusNotFound, unknown.status, "%s", unknown.body)
	noTz := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/"+id+"/complete", map[string]any{"performed_date": "2024-04-01"}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, noTz.status, "%s", noTz.body)

	resp := doRequest(t, http.MethodPost, path, map[string]any{"performed_date": "2024-04-01", "performed_time": "10:30"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		FactEventID string `json:"fact_event_id"`
	}
	resp.decode(t, &body)
	require.NotEmpty(t, body.FactEventID)

	done := getVaccination(t, tokens.AccessToken, id)
	require.NotNil(t, done.CompletedAt)
	require.Equal(t, "2024-04-01", *done.CompletedOn)
	require.Nil(t, done.NextDate)
	require.Nil(t, done.NextPlanID)
	require.Empty(t, done.ExtraReminders)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder`))
	_ = item
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE id = $1 AND type = 'vaccination' AND has_time AND date_time = '2024-04-01T07:30:00Z'`, body.FactEventID))

	again := doRequest(t, http.MethodPost, path, map[string]any{"performed_date": "2024-04-02"}, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, again.status, "%s", again.body)

	// Вакцинация без next_date — 409; без времени факт без времени.
	noNext := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{"name": "Plague", "administered_date": "2024-01-01"})
	conflict := doRequest(t, http.MethodPost, "/vaccinations/"+noNext+"/complete?tz=UTC", map[string]any{"performed_date": "2024-04-01"}, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, conflict.status, "%s", conflict.body)
	withNext := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Plague", "administered_date": "2024-01-01", "next_date": futureDate(10),
	})
	dateOnly := doRequest(t, http.MethodPost, "/vaccinations/"+withNext+"/complete?tz=UTC", map[string]any{"performed_date": "2024-05-05"}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, dateOnly.status, "%s", dateOnly.body)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE NOT has_time AND date_time = '2024-05-05T00:00:00Z' AND type = 'vaccination'`))
}

// Роль view не может отметить вакцинацию выполненной (403), роль full — может.
func TestVaccinationRework_CompleteRoles(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Анна")
	viewer := newAccessUser(t, "Борис")
	petID := createPet(t, owner.token, "Барсик")
	grantAccess(t, owner, viewer, petID, "view")
	id := createVaccinationReturningID(t, owner.token, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-01-01", "next_date": futureDate(10),
	})

	forbidden := doRequest(t, http.MethodPost, "/vaccinations/"+id+"/complete?tz=UTC", map[string]any{"performed_date": "2024-04-01"}, viewer.token)
	require.Equalf(t, http.StatusForbidden, forbidden.status, "%s", forbidden.body)
	require.Equal(t, http.StatusOK, doRequest(t, http.MethodGet, "/vaccinations/"+id, nil, viewer.token).status)
}

// Связанные вакцинации: создание с previous_vaccination_id закрывает
// предыдущую; 404/400/409; цикл при редактировании; has_successor;
// удаление звеньев.
func TestVaccinationRework_PreviousVaccinationLinks(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	otherPet := createPet(t, tokens.AccessToken, "Мурзик")

	a, itemA := createVaccinationWithExtras(t, tokens.AccessToken, petID)
	require.Equal(t, 3, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	// Создание продолжения закрывает предыдущую: напоминания удалены, next_date
	// очищена, completed_on = administered_date новой.
	b := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies 2", "administered_date": "2024-06-01", "skip_administered_event": true,
		"previous_vaccination_id": a, "next_date": futureDate(300),
	})
	closed := getVaccination(t, tokens.AccessToken, a)
	require.NotNil(t, closed.CompletedAt)
	require.Equal(t, "2024-06-01", *closed.CompletedOn)
	require.Nil(t, closed.NextDate)
	require.Nil(t, closed.NextPlanID)
	require.Empty(t, closed.ExtraReminders)
	require.True(t, closed.HasSuccessor)
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Nil(t, closed.PreviousID)
	// Факт для закрытой не создаётся (у неё остаётся свой факт на дату введения).
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE type = 'vaccination'`))
	_ = itemA

	second := getVaccination(t, tokens.AccessToken, b)
	require.NotNil(t, second.PreviousID)
	require.Equal(t, a, *second.PreviousID)
	require.False(t, second.HasSuccessor)

	// 409: у a уже есть продолжение.
	conflict := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "Rabies 3", "administered_date": "2024-06-02", "previous_vaccination_id": a,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, conflict.status, "%s", conflict.body)

	// 404: не найдена; 400: другой питомец.
	missing := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "X", "administered_date": "2024-06-02", "previous_vaccination_id": uuid.NewString(),
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusNotFound, missing.status, "%s", missing.body)
	foreign := createVaccinationReturningID(t, tokens.AccessToken, otherPet, map[string]any{"name": "Y", "administered_date": "2024-01-01"})
	otherPetLink := doRequest(t, http.MethodPost, "/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{
		"name": "X", "administered_date": "2024-06-02", "previous_vaccination_id": foreign,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, otherPetLink.status, "%s", otherPetLink.body)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination WHERE pet_id = $1`, petID))

	// PATCH: сама на себя и цикл — 400.
	self := doRequest(t, http.MethodPatch, "/vaccinations/"+b+"?tz=UTC", map[string]any{"previous_vaccination_id": b}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, self.status, "%s", self.body)
	cycle := doRequest(t, http.MethodPatch, "/vaccinations/"+a+"?tz=UTC", map[string]any{"previous_vaccination_id": b}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, cycle.status, "%s", cycle.body)

	// PATCH: смена связи закрывает новую предыдущую, прежняя не переоткрывается.
	c := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Other", "administered_date": "2024-01-01", "next_date": futureDate(100), "add_reminder_on_next": true,
	})
	relink := doRequest(t, http.MethodPatch, "/vaccinations/"+b+"?tz=UTC", map[string]any{"previous_vaccination_id": c}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, relink.status, "%s", relink.body)
	require.NotNil(t, getVaccination(t, tokens.AccessToken, c).CompletedAt)
	require.True(t, getVaccination(t, tokens.AccessToken, c).HasSuccessor)
	require.False(t, getVaccination(t, tokens.AccessToken, a).HasSuccessor)
	require.NotNil(t, getVaccination(t, tokens.AccessToken, a).CompletedAt, "прежняя предыдущая не переоткрывается")
	require.Equal(t, c, *getVaccination(t, tokens.AccessToken, b).PreviousID)

	// null снимает связь без последствий.
	unlink := doRequest(t, http.MethodPatch, "/vaccinations/"+b+"?tz=UTC", map[string]any{"previous_vaccination_id": nil}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, unlink.status, "%s", unlink.body)
	require.Nil(t, getVaccination(t, tokens.AccessToken, b).PreviousID)
	require.False(t, getVaccination(t, tokens.AccessToken, c).HasSuccessor)
	require.NotNil(t, getVaccination(t, tokens.AccessToken, c).CompletedAt)

	// Удаление: у продолжения связь не отдаётся, у предыдущей has_successor false.
	d := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Chain", "administered_date": "2024-07-01", "skip_administered_event": true, "previous_vaccination_id": c,
	})
	require.True(t, getVaccination(t, tokens.AccessToken, c).HasSuccessor)
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/vaccinations/"+d, nil, tokens.AccessToken).status)
	require.False(t, getVaccination(t, tokens.AccessToken, c).HasSuccessor)
	require.NotNil(t, getVaccination(t, tokens.AccessToken, c).CompletedAt, "предыдущая остаётся завершённой")
	e := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Chain 2", "administered_date": "2024-07-02", "skip_administered_event": true, "previous_vaccination_id": c,
	})
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/vaccinations/"+c, nil, tokens.AccessToken).status)
	require.Nil(t, getVaccination(t, tokens.AccessToken, e).PreviousID)
}

// Массовое создание: независимые записи по питомцам, атомарность, права,
// запрещённые поля, идемпотентность.
func TestVaccinationRework_BulkCreate(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Анна")
	petA := createPet(t, owner.token, "Барсик")
	petB := createPet(t, owner.token, "Мурзик")
	body := map[string]any{
		"pet_ids": []string{petA, petB}, "name": "Rabies", "administered_date": "2024-03-10",
		"next_date": futureDate(30), "add_reminder_on_next": true, "next_reminder_repeat": "daily",
		"extra_reminders": []map[string]any{extraReminder(futureDate(10), "08:00")},
		"manufacturer":    "Nobivac",
	}
	key := map[string]string{"Idempotency-Key": uuid.NewString()}
	resp := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", body, owner.token, key)
	require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
	var created struct {
		Items []struct {
			PetID               string  `json:"pet_id"`
			ID                  string  `json:"id"`
			AdministeredEventID *string `json:"administered_event_id"`
			NextPlanID          *string `json:"next_plan_id"`
		} `json:"items"`
	}
	resp.decode(t, &created)
	require.Len(t, created.Items, 2)
	require.Equal(t, petA, created.Items[0].PetID)
	require.Equal(t, petB, created.Items[1].PetID)
	require.NotNil(t, created.Items[0].AdministeredEventID)
	require.NotNil(t, created.Items[0].NextPlanID)
	require.NotEqual(t, created.Items[0].ID, created.Items[1].ID)

	// У каждого питомца свои факт, напоминания и повтор.
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM event WHERE type = 'vaccination'`))
	require.Equal(t, 4, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND repeat_interval_days = 1`))
	for _, it := range created.Items {
		item := getVaccination(t, owner.token, it.ID)
		require.Equal(t, "Nobivac", *item.Manufacturer)
		require.Equal(t, "daily", item.NextReminderRepeat)
		require.Len(t, item.ExtraReminders, 1)
	}

	// Повтор с тем же ключом не создаёт новых записей.
	replay := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", body, owner.token, key)
	require.Equalf(t, http.StatusCreated, replay.status, "%s", replay.body)
	var replayed struct {
		Items []struct {
			PetID               string  `json:"pet_id"`
			ID                  string  `json:"id"`
			AdministeredEventID *string `json:"administered_event_id"`
		} `json:"items"`
	}
	replay.decode(t, &replayed)
	require.Len(t, replayed.Items, 2)
	require.Equal(t, created.Items[0].ID, replayed.Items[0].ID)
	require.Equal(t, created.Items[1].ID, replayed.Items[1].ID)
	require.Nil(t, replayed.Items[0].AdministeredEventID)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 4, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	// Записи независимы: удаление одной не затрагивает другую.
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/vaccinations/"+created.Items[0].ID, nil, owner.token).status)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM vaccination WHERE deleted_at IS NULL`))
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))

	// Запрещённые поля и неверный набор — 400.
	for name, extra := range map[string]map[string]any{
		"skip_administered_event": {"skip_administered_event": true},
		"previous_vaccination_id": {"previous_vaccination_id": created.Items[1].ID},
	} {
		bad := map[string]any{"pet_ids": []string{petA}, "name": "X", "administered_date": "2024-03-10"}
		for k, v := range extra {
			bad[k] = v
		}
		r := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", bad, owner.token)
		require.Equalf(t, http.StatusBadRequest, r.status, "%s: %s", name, r.body)
	}
	for name, ids := range map[string][]string{
		"пустой":  {},
		"повтор":  {petA, petA},
		"не uuid": {"nope"},
	} {
		r := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
			"pet_ids": ids, "name": "X", "administered_date": "2024-03-10",
		}, owner.token)
		require.Equalf(t, http.StatusBadRequest, r.status, "%s: %s", name, r.body)
	}
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = uuid.NewString()
	}
	many := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
		"pet_ids": eleven, "name": "X", "administered_date": "2024-03-10",
	}, owner.token)
	require.Equalf(t, http.StatusBadRequest, many.status, "%s", many.body)
	noTz := doUnvalidatedRequest(t, http.MethodPost, "/vaccinations/bulk", map[string]any{
		"pet_ids": []string{petA}, "name": "X", "administered_date": "2024-03-10",
	}, owner.token)
	require.Equalf(t, http.StatusBadRequest, noTz.status, "%s", noTz.body)
}

// Массовое создание атомарно: ошибка по любому питомцу (чужой — 404, роль
// view — 403, момент напоминания в прошлом — 400) отклоняет запрос целиком.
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

	post := func(ids ...string) apiResponse {
		return doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
			"pet_ids": ids, "name": "Rabies", "administered_date": "2024-03-10",
			"next_date": futureDate(30), "add_reminder_on_next": true,
		}, owner.token)
	}
	nothing := func() {
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM vaccination`))
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM event`))
		require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
	}

	require.Equal(t, http.StatusNotFound, post(petA, petForeign).status)
	nothing()
	require.Equal(t, http.StatusForbidden, post(petA, petView).status)
	nothing()
	// 404 приоритетнее 403.
	require.Equal(t, http.StatusNotFound, post(petView, petForeign).status)
	nothing()

	// Мягко удалённый питомец набора — 404.
	petGone := createPet(t, owner.token, "Удалён")
	require.Equal(t, http.StatusNoContent, doRequest(t, http.MethodDelete, "/pet/"+petGone, nil, owner.token).status)
	require.Equal(t, http.StatusNotFound, post(petA, petGone).status)
	nothing()

	// Ошибка создания по одному питомцу (напоминание в прошлом) откатывает всё.
	past := doRequest(t, http.MethodPost, "/vaccinations/bulk?tz=UTC", map[string]any{
		"pet_ids": []string{petA, petFull}, "name": "Rabies", "administered_date": "2024-03-10",
		"next_date": "2024-04-01", "add_reminder_on_next": true,
	}, owner.token)
	require.Equalf(t, http.StatusBadRequest, past.status, "%s", past.body)
	nothing()

	// Роль full допустима.
	ok := post(petA, petFull)
	require.Equalf(t, http.StatusCreated, ok.status, "%s", ok.body)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vaccination`))
}

// «Отложить»: shift_extra_reminders сдвигает дополнительные напоминания на то
// же число дней; истёкшие удаляются; без смены next_date либо вместе с
// extra_reminders — 400; без флага дополнительные не меняются.
func TestVaccinationRework_ShiftExtraReminders(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id, _ := createVaccinationWithExtras(t, tokens.AccessToken, petID) // next +30, extras +10 08:00 и +20 09:00
	path := "/vaccinations/" + id + "?tz=UTC"

	// Без флага — дополнительные остаются на месте.
	plain := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(32)}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, plain.status, "%s", plain.body)
	items := listVaccinations(t, tokens.AccessToken, petID)
	require.Equal(t, futureDate(10), items[0].ExtraReminders[0].Date)
	require.Equal(t, futureDate(20), items[0].ExtraReminders[1].Date)

	// Ошибки флага.
	noChange := doRequest(t, http.MethodPatch, path, map[string]any{"shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, noChange.status, "%s", noChange.body)
	sameDate := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(32), "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, sameDate.status, "%s", sameDate.body)
	withExtras := doRequest(t, http.MethodPatch, path, map[string]any{
		"next_date": futureDate(35), "shift_extra_reminders": true,
		"extra_reminders": []map[string]any{extraReminder(futureDate(11), "08:00")},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, withExtras.status, "%s", withExtras.body)
	cleared := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": nil, "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, cleared.status, "%s", cleared.body)
	items = listVaccinations(t, tokens.AccessToken, petID)
	require.Equal(t, futureDate(32), *items[0].NextDate)
	require.Len(t, items[0].ExtraReminders, 2)

	// Сдвиг вперёд на 5 дней: +10 -> +15, +20 -> +25, время сохраняется, value обновлено.
	shift := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(37), "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, shift.status, "%s", shift.body)
	items = listVaccinations(t, tokens.AccessToken, petID)
	require.Equal(t, futureDate(37), *items[0].NextDate)
	require.Len(t, items[0].ExtraReminders, 2)
	require.Equal(t, futureDate(15), items[0].ExtraReminders[0].Date)
	require.Equal(t, "08:00", items[0].ExtraReminders[0].Time)
	require.Equal(t, futureDate(25), items[0].ExtraReminders[1].Date)
	require.Equal(t, "09:00", items[0].ExtraReminders[1].Time)
	assertExtrasVaccinationDate(t, tokens.AccessToken, items[0], "Rabies", futureDate(37))
	moved := getReminderPlan(t, tokens.AccessToken, items[0].ExtraReminders[0].PlanID)
	require.Equal(t, futureDate(15)+"T08:00:00Z", moved.Reminders[0].RemindAt)
	require.Equal(t, futureDate(37)+"T10:00:00Z", getReminderPlan(t, tokens.AccessToken, *items[0].NextPlanID).Reminders[0].RemindAt)

	// Сдвиг назад: напоминание, чей новый момент не в будущем, удаляется
	// (не ошибка): +15 -> -7 удалено, +25 -> +3 остаётся.
	back := doRequest(t, http.MethodPatch, path, map[string]any{"next_date": futureDate(15), "shift_extra_reminders": true}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, back.status, "%s", back.body)
	items = listVaccinations(t, tokens.AccessToken, petID)
	require.Len(t, items[0].ExtraReminders, 1)
	require.Equal(t, futureDate(3), items[0].ExtraReminders[0].Date)
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM reminder_plan`))
}

// Основное напоминание (календарь) при переносе даты вперёд: дата дополнительного
// не позже next_date проверяется по датам, равная дата допустима при различных
// моментах.
func TestVaccinationRework_ExtraOnSameDateAsNext(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	id := createVaccinationReturningID(t, tokens.AccessToken, petID, map[string]any{
		"name": "Rabies", "administered_date": "2024-03-10", "next_date": futureDate(30), "add_reminder_on_next": true,
		"next_reminder_time": "10:00",
		"extra_reminders":    []map[string]any{extraReminder(futureDate(30), "08:00")},
	})
	require.Len(t, getVaccination(t, tokens.AccessToken, id).ExtraReminders, 1)

	sameMoment := doRequest(t, http.MethodPatch, "/vaccinations/"+id+"?tz=UTC", map[string]any{
		"extra_reminders": []map[string]any{extraReminder(futureDate(30), "10:00")},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, sameMoment.status, "%s", sameMoment.body)
	later := doRequest(t, http.MethodPatch, "/vaccinations/"+id+"?tz=UTC", map[string]any{
		"extra_reminders": []map[string]any{extraReminder(futureDate(31), "08:00")},
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusBadRequest, later.status, "%s", later.body)
}

// Импорт: has_time у события, сведения о вакцине, completed_on, связь с
// предыдущей и repeat_interval_days настроек напоминания на следующую дату.
func TestVaccinationRework_Import(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	plan := func(localID string, extra map[string]any) map[string]any {
		p := map[string]any{
			"local_id": localID, "pet_local_ids": []string{"local-cat"}, "type": "vaccination",
			"value": map[string]any{"name": "Rabies"}, "frequency_type": "once",
			"times": []string{"09:00"}, "start_date": futureDate(30), "tz": "UTC",
			"reminders": []map[string]any{{"local_id": localID + "-r", "remind_at": futureDate(30) + "T09:00:00Z"}},
		}
		for k, v := range extra {
			p[k] = v
		}
		return p
	}
	body := map[string]any{
		"pets": []map[string]any{{"local_id": "local-cat", "name": "Барсик", "species": "cat"}},
		"events": []map[string]any{
			{"local_id": "ev-date", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-01T00:00:00Z", "type": "vaccination",
				"value": map[string]any{"name": "Rabies"}, "has_time": false},
			{"local_id": "ev-time", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-02T10:00:00Z", "type": "other",
				"value": map[string]any{"label": "x"}},
		},
		"reminder_plans": []map[string]any{plan("plan-next", map[string]any{"repeat_interval_days": 3})},
		"vaccinations": []map[string]any{
			{
				"local_id": "vac-old", "pet_local_id": "local-cat", "name": "Rabies", "administered_date": "2023-01-01",
				"administered_event_local_id": "ev-date", "completed_at": "2024-01-01T08:00:00Z", "completed_on": "2024-01-01",
				"manufacturer": "Nobivac", "batch_number": "B-1", "batch_expires_on": "2025-05-05", "clinic": "Вет", "veterinarian": "Иванов",
			},
			{
				"local_id": "vac-new", "pet_local_id": "local-cat", "name": "Rabies", "administered_date": "2024-01-01",
				"previous_vaccination_local_id": "vac-old", "next_date": futureDate(30), "next_reminder_plan_local_id": "plan-next",
			},
		},
	}
	resp := doRequest(t, http.MethodPost, "/import/local-data", body, tokens.AccessToken, map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var result struct {
		Vaccinations []struct {
			LocalID string `json:"local_id"`
			ID      string `json:"id"`
		} `json:"vaccinations"`
	}
	resp.decode(t, &result)
	oldID, newID := result.Vaccinations[0].ID, result.Vaccinations[1].ID

	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE NOT has_time AND date_time = '2024-01-01T00:00:00Z'`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM event WHERE has_time AND type = 'other'`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM reminder_plan WHERE source = 'vaccination' AND repeat_interval_days = 3`))

	old := getVaccination(t, tokens.AccessToken, oldID)
	require.Equal(t, "2024-01-01", *old.CompletedOn)
	require.Equal(t, "Nobivac", *old.Manufacturer)
	require.Equal(t, "B-1", *old.BatchNumber)
	require.Equal(t, "2025-05-05", *old.BatchExpiresOn)
	require.Equal(t, "Вет", *old.Clinic)
	require.Equal(t, "Иванов", *old.Veterinarian)
	require.True(t, old.HasSuccessor)
	require.Nil(t, old.AdministeredTime)
	fresh := getVaccination(t, tokens.AccessToken, newID)
	require.Equal(t, oldID, *fresh.PreviousID)
	require.Equal(t, "every_3_days", fresh.NextReminderRepeat)
	require.Equal(t, "09:00", *fresh.NextReminderTime)
}

// Импорт: недопустимые комбинации — 400, ничего не сохраняется.
func TestVaccinationRework_ImportRejected(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	basePlan := func(extra map[string]any) map[string]any {
		p := map[string]any{
			"local_id": "plan-1", "pet_local_ids": []string{"local-cat"}, "type": "vaccination",
			"value": map[string]any{"name": "Rabies"}, "frequency_type": "once",
			"times": []string{"09:00"}, "start_date": futureDate(30), "tz": "UTC",
			"reminders": []map[string]any{{"local_id": "r-1", "remind_at": futureDate(30) + "T09:00:00Z"}},
		}
		for k, v := range extra {
			p[k] = v
		}
		return p
	}
	vac := func(local string, extra map[string]any) map[string]any {
		v := map[string]any{"local_id": local, "pet_local_id": "local-cat", "name": "Rabies", "administered_date": "2024-01-01"}
		for k, val := range extra {
			v[k] = val
		}
		return v
	}
	cases := map[string]struct {
		plans []map[string]any
		vacs  []map[string]any
		event map[string]any
	}{
		"repeat без ссылки next": {plans: []map[string]any{basePlan(map[string]any{"repeat_interval_days": 2})}, vacs: []map[string]any{vac("v1", nil)}},
		"repeat вне 1..3": {
			plans: []map[string]any{basePlan(map[string]any{"repeat_interval_days": 5})},
			vacs:  []map[string]any{vac("v1", map[string]any{"next_date": futureDate(30), "next_reminder_plan_local_id": "plan-1"})},
		},
		"previous на себя":               {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "v1"})}},
		"previous не найден":             {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "nope"})}},
		"два продолжения":                {vacs: []map[string]any{vac("v0", nil), vac("v1", map[string]any{"previous_vaccination_local_id": "v0"}), vac("v2", map[string]any{"previous_vaccination_local_id": "v0"})}},
		"цикл":                           {vacs: []map[string]any{vac("v1", map[string]any{"previous_vaccination_local_id": "v2"}), vac("v2", map[string]any{"previous_vaccination_local_id": "v1"})}},
		"event без времени не в полночь": {event: map[string]any{"local_id": "e1", "pet_local_ids": []string{"local-cat"}, "date": "2024-01-01T10:00:00Z", "type": "other", "value": map[string]any{"label": "x"}, "has_time": false}},
		"vaccination_at устарело":        {plans: []map[string]any{basePlan(map[string]any{"value": map[string]any{"name": "Rabies", "vaccination_at": futureDate(30) + "T09:00:00Z"}})}},
	}
	for name, c := range cases {
		events := []map[string]any{}
		if c.event != nil {
			events = append(events, c.event)
		}
		plans := c.plans
		if plans == nil {
			plans = []map[string]any{}
		}
		vacs := c.vacs
		if vacs == nil {
			vacs = []map[string]any{}
		}
		req := map[string]any{
			"pets":           []map[string]any{{"local_id": "local-cat", "name": "Барсик", "species": "cat"}},
			"events":         events,
			"reminder_plans": plans,
			"vaccinations":   vacs,
		}
		resp := doUnvalidatedRequest(t, http.MethodPost, "/import/local-data", req, tokens.AccessToken, map[string]string{"Idempotency-Key": uuid.NewString()})
		require.Equalf(t, http.StatusBadRequest, resp.status, "%s: %s", name, resp.body)
	}
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM vaccination`))
	require.Equal(t, 0, countRows(t, `SELECT COUNT(*) FROM event`))
}
