package database

import (
	"database/sql"
	"encoding/json"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// PetTask — незавершённое напоминание, показываемое у питомца в списке.
type PetTask struct {
	ReminderID uuid.UUID
	Type       string
	Value      json.RawMessage
	RemindAt   time.Time
	// SourceTitle — название лекарства или вакцинации либо причина визита.
	SourceTitle sql.NullString
}

// GetPetTasks возвращает для каждого питомца из petIDs одно дело: последнее
// наступившее (remind_at < now) незавершённое напоминание, а если таких нет —
// ближайшее с remind_at < until. Учитываются настройки, видимые userID и
// привязанные к питомцу (в том числе общие с другими питомцами). Питомцы без
// дел в результате отсутствуют.
func GetPetTasks(userID string, petIDs []uuid.UUID, now, until time.Time) (map[uuid.UUID]PetTask, error) {
	result := make(map[uuid.UUID]PetTask, len(petIDs))
	if len(petIDs) == 0 {
		return result, nil
	}

	rows, err := DB.Query(`
	SELECT pets.pet_id, task.id, task.type, task.value, task.remind_at, task.source_title
	FROM unnest($2::uuid[]) AS pets(pet_id)
	CROSS JOIN LATERAL (
		SELECT r.id, p.type, p.value, r.remind_at, `+reminderSourceTitle+` AS source_title
		FROM reminder_plan_pet own_link
		JOIN reminder_plan p ON p.id = own_link.plan_id
		JOIN reminder r ON r.plan_id = p.id`+reminderPlanJoins+`
		WHERE own_link.pet_id = pets.pet_id
		AND r.closed_at IS NULL
		AND r.remind_at < $4
		AND `+reminderPlanReadableClause("$1")+`
		ORDER BY (r.remind_at >= $3),
		         CASE WHEN r.remind_at < $3 THEN r.remind_at END DESC,
		         r.remind_at, r.id
		LIMIT 1
	) task`, userID, pq.Array(petIDs), now.UTC(), until.UTC())
	if err != nil {
		log.Println("GetPetTasks error:", err)
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var petID uuid.UUID
		var task PetTask
		var value []byte
		if err := rows.Scan(&petID, &task.ReminderID, &task.Type, &value, &task.RemindAt, &task.SourceTitle); err != nil {
			return nil, err
		}
		task.Value = value
		result[petID] = task
	}
	return result, rows.Err()
}
