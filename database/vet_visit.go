// Визиты к ветеринару: строки vet_visit и настройки напоминаний визита
// (reminder_plan с source = vet_visit).
package database

import (
	"database/sql"
	"myauthservice/models"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// VetVisitInsert — поля вставляемой строки vet_visit.
type VetVisitInsert struct {
	PetID     uuid.UUID
	UserID    string
	VisitDate time.Time
	// VisitTime — 'HH:MM' либо NULL.
	VisitTime       sql.NullString
	Reason          string
	Clinic          sql.NullString
	Cost            sql.NullFloat64
	Note            sql.NullString
	PreviousVisitID uuid.NullUUID
	CompletedAt     sql.NullTime
	EventID         uuid.NullUUID
	IdempotencyKey  string
}

// InsertVetVisitWith вставляет визит.
func InsertVetVisitWith(exec dbExecutor, v VetVisitInsert) (uuid.UUID, error) {
	var id uuid.UUID
	err := exec.QueryRow(`
		INSERT INTO vet_visit (pet_id, visit_date, visit_time, reason, clinic, cost, note,
		                       previous_visit_id, completed_at, event_id, idempotency_key, user_id)
		VALUES ($1, $2, $3::time, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id
	`, v.PetID, v.VisitDate, v.VisitTime, v.Reason, v.Clinic, v.Cost, v.Note,
		v.PreviousVisitID, v.CompletedAt, v.EventID, idempotencyKeyToNullString(v.IdempotencyKey), v.UserID).Scan(&id)
	return id, err
}

// vetVisitColumns — столбцы визита в порядке scanVetVisit (алиас v):
// previous_visit_id не отдаётся, если тот визит удалён; видимый факт — не
// удалённое событие, привязанное к питомцу визита.
const vetVisitColumns = `v.id, v.pet_id, v.visit_date, to_char(v.visit_time, 'HH24:MI'), v.reason, v.clinic, v.cost, v.note,
	(SELECT prev.id FROM vet_visit prev WHERE prev.id = v.previous_visit_id AND prev.deleted_at IS NULL),
	v.completed_at, v.event_id,
	(SELECT e.id FROM event e JOIN event_pet ep ON ep.event_id = e.id AND ep.pet_id = v.pet_id
	  WHERE e.id = v.event_id AND e.deleted_at IS NULL),
	v.deleted_at`

func scanVetVisit(scan func(dest ...any) error) (models.VetVisitDB, error) {
	var v models.VetVisitDB
	err := scan(&v.ID, &v.PetID, &v.VisitDate, &v.VisitTime, &v.Reason, &v.Clinic, &v.Cost, &v.Note,
		&v.PreviousVisitID, &v.CompletedAt, &v.EventID, &v.VisibleEventID, &v.DeletedAt)
	return v, err
}

// GetVetVisitsByPetID возвращает неудалённые визиты питомца по дате, затем
// времени приёма по убыванию.
func GetVetVisitsByPetID(petID uuid.UUID, limit, offset int) ([]models.VetVisitDB, error) {
	rows, err := DB.Query(`
		SELECT `+vetVisitColumns+`
		FROM vet_visit v
		WHERE v.pet_id = $1 AND v.deleted_at IS NULL
		ORDER BY v.visit_date DESC, v.visit_time DESC NULLS LAST, v.created_at DESC, v.id
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.VetVisitDB
	for rows.Next() {
		v, err := scanVetVisit(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func GetVetVisitByIDForUpdate(id uuid.UUID) (*models.VetVisitDB, error) {
	return GetVetVisitByIDWith(DB, id, false)
}

// GetVetVisitByIDWith читает неудалённый визит; lock=true блокирует строку до
// конца транзакции.
func GetVetVisitByIDWith(exec dbExecutor, id uuid.UUID, lock bool) (*models.VetVisitDB, error) {
	query := `SELECT ` + vetVisitColumns + ` FROM vet_visit v WHERE v.id = $1 AND v.deleted_at IS NULL`
	if lock {
		query += ` FOR UPDATE OF v`
	}
	v, err := scanVetVisit(exec.QueryRow(query, id).Scan)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// VetVisitUpdate — изменения строки vet_visit; nil-поле не меняется.
type VetVisitUpdate struct {
	VisitDate   *time.Time
	VisitTime   *sql.NullString
	Reason      *string
	Clinic      *sql.NullString
	Cost        *sql.NullFloat64
	Note        *sql.NullString
	CompletedAt *sql.NullTime
	EventID     *uuid.NullUUID
}

// UpdateVetVisitWith обновляет только заданные поля.
func UpdateVetVisitWith(exec dbExecutor, id uuid.UUID, upd VetVisitUpdate) error {
	var set updateSet
	if upd.VisitDate != nil {
		set.add("visit_date", *upd.VisitDate)
	}
	if upd.VisitTime != nil {
		set.add("visit_time", *upd.VisitTime)
	}
	if upd.Reason != nil {
		set.add("reason", *upd.Reason)
	}
	if upd.Clinic != nil {
		set.add("clinic", *upd.Clinic)
	}
	if upd.Cost != nil {
		set.add("cost", *upd.Cost)
	}
	if upd.Note != nil {
		set.add("note", *upd.Note)
	}
	if upd.CompletedAt != nil {
		set.add("completed_at", *upd.CompletedAt)
	}
	if upd.EventID != nil {
		set.add("event_id", *upd.EventID)
	}
	return set.exec(exec, "vet_visit", id)
}

// SetVetVisitPreviousWith записывает ссылку повторного визита (перенос
// локальных данных: ссылки пишутся после вставки всех визитов).
func SetVetVisitPreviousWith(exec dbExecutor, id, previousID uuid.UUID) error {
	_, err := exec.Exec(`UPDATE vet_visit SET previous_visit_id = $1 WHERE id = $2`, previousID, id)
	return err
}

// HasFollowUpWith сообщает, что у визита previousID уже есть неудалённый
// повторный визит на ту же дату и время.
func HasFollowUpWith(exec dbExecutor, previousID uuid.UUID, date time.Time, timeOfDay sql.NullString) (bool, error) {
	var exists bool
	err := exec.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM vet_visit
			WHERE previous_visit_id = $1 AND deleted_at IS NULL
			  AND visit_date = $2 AND visit_time IS NOT DISTINCT FROM $3::time
		)
	`, previousID, date, timeOfDay).Scan(&exists)
	return exists, err
}

// SoftDeleteVetVisitWith мягко удаляет визит.
func SoftDeleteVetVisitWith(exec dbExecutor, id uuid.UUID) error {
	return softDeleteByID(exec, "vet_visit", id)
}

func CheckVetVisitFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("vet_visit", id, userID)
}

// ListVetVisitPlansWith возвращает настройки напоминаний визитов visitIDs по
// визиту и моменту; lock=true блокирует строки настроек до конца транзакции.
func ListVetVisitPlansWith(exec dbExecutor, visitIDs []uuid.UUID, lock bool) ([]models.ReminderPlanDB, error) {
	if len(visitIDs) == 0 {
		return nil, nil
	}
	query := `
		SELECT ` + reminderPlanColumns + `
		FROM reminder_plan p
		WHERE p.source = 'vet_visit' AND p.source_id = ANY($1)
		ORDER BY p.source_id, p.start_date, p.times[1], p.id`
	if lock {
		query += ` FOR UPDATE OF p`
	}
	rows, err := exec.Query(query, pq.Array(visitIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var plans []models.ReminderPlanDB
	for rows.Next() {
		plan, err := scanReminderPlan(rows.Scan)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, rows.Err()
}

// MoveOpenReminderWith переносит незавершённое напоминание разовых настроек на
// новый момент, сохраняя само напоминание и его файлы. У настроек визита
// напоминание ровно одно.
func MoveOpenReminderWith(exec dbExecutor, planID uuid.UUID, remindAt time.Time) error {
	_, err := exec.Exec(`UPDATE reminder SET remind_at = $1 WHERE plan_id = $2 AND closed_at IS NULL`, remindAt.UTC(), planID)
	return err
}
