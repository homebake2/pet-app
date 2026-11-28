//go:build integration

package integration

import (
	"net/http"
	"testing"

	"myauthservice/database"

	"github.com/stretchr/testify/require"
)

type petListTaskBody struct {
	Items []struct {
		ID   string `json:"id"`
		Task *struct {
			ReminderID string `json:"reminder_id"`
			Type       string `json:"type"`
			Value      struct {
				Label string `json:"label"`
			} `json:"value"`
			RemindAt string `json:"remind_at"`
		} `json:"task"`
	} `json:"items"`
}

func listPetTasks(t *testing.T, token string) petListTaskBody {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/pet", nil, token)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body petListTaskBody
	resp.decode(t, &body)
	require.Len(t, body.Items, 1)
	return body
}

func moveReminder(t *testing.T, reminderID, interval string) {
	t.Helper()
	_, err := database.DB.Exec(`UPDATE reminder SET remind_at = now() + $2::interval WHERE id = $1`, reminderID, interval)
	require.NoError(t, err)
}

// Дело питомца: последнее наступившее незавершённое напоминание, иначе
// ближайшее в пределах 7 дней, иначе поля нет.
func TestPetList_Task(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	require.Nil(t, listPetTasks(t, tokens.AccessToken).Items[0].Task)

	plan := func(label string, days int) string {
		return createOncePlan(t, tokens.AccessToken, petID, "other", map[string]any{"label": label}, futureDate(days), "12:00").Reminders[0].ID
	}

	far := plan("Далёкое", 30)
	require.Nil(t, listPetTasks(t, tokens.AccessToken).Items[0].Task)

	later := plan("Позже", 5)
	soon := plan("Скоро", 2)
	task := listPetTasks(t, tokens.AccessToken).Items[0].Task
	require.NotNil(t, task)
	require.Equal(t, soon, task.ReminderID)
	require.Equal(t, "other", task.Type)
	require.Equal(t, "Скоро", task.Value.Label)

	// Наступившее важнее будущего; из наступивших — самое свежее.
	moveReminder(t, far, "-10 days")
	require.Equal(t, far, listPetTasks(t, tokens.AccessToken).Items[0].Task.ReminderID)
	moveReminder(t, later, "-1 hour")
	require.Equal(t, later, listPetTasks(t, tokens.AccessToken).Items[0].Task.ReminderID)

	// Чужой пользователь этих напоминаний не получает.
	other := registerUser(t, uniqueLogin(t)+"x", "password123")
	createPet(t, other.AccessToken, "Рекс")
	require.Nil(t, listPetTasks(t, other.AccessToken).Items[0].Task)
}
