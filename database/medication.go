// Лекарства: строки medication и сведения о наборе напоминаний и фактах
// приёма, нужные ответам API.
package database

import (
	"database/sql"
	"encoding/json"
	"myauthservice/models"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// MedicationInsert — поля вставляемой строки medication.
type MedicationInsert struct {
	PetID  uuid.UUID
	UserID string
	Name   string
	Dosage string
	models.MedicationSchedule
	FinishedOn       sql.NullTime
	RemindersEnabled bool
	VetVisitID       uuid.NullUUID
	Note             sql.NullString
	IdempotencyKey   string
}

// medicationStagesToNullString сериализует этапы расписания: у лекарства «по
// необходимости» — SQL NULL.
func medicationStagesToNullString(schedule models.MedicationSchedule) (sql.NullString, error) {
	if schedule.AsNeeded {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(schedule.Stages)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(b), Valid: true}, nil
}

// InsertMedicationWith вставляет лекарство.
func InsertMedicationWith(exec dbExecutor, m MedicationInsert) (uuid.UUID, error) {
	stages, err := medicationStagesToNullString(m.MedicationSchedule)
	if err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err = exec.QueryRow(`
		INSERT INTO medication (pet_id, name, dosage, as_needed, start_date, end_date, stages,
		                        finished_on, reminders_enabled, vet_visit_id, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING id
	`, m.PetID, m.Name, m.Dosage, m.AsNeeded, m.StartDate, m.EndDate, stages,
		m.FinishedOn, m.RemindersEnabled, m.VetVisitID, m.Note,
		idempotencyKeyToNullString(m.IdempotencyKey), m.UserID).Scan(&id)
	return id, err
}

// medicationColumns — столбцы лекарства в порядке scanMedication (алиас m):
// vet_visit_id не отдаётся, если визит удалён.
const medicationColumns = `m.id, m.pet_id, m.name, m.dosage, m.as_needed, m.start_date, m.end_date, m.stages,
	m.finished_on, m.reminders_enabled, m.reminder_plan_id,
	(SELECT v.id FROM vet_visit v WHERE v.id = m.vet_visit_id AND v.deleted_at IS NULL),
	m.note, m.deleted_at, m.created_at`

func scanMedication(scan func(dest ...any) error) (models.MedicationDB, error) {
	var m models.MedicationDB
	var stages []byte
	err := scan(&m.ID, &m.PetID, &m.Name, &m.Dosage, &m.AsNeeded, &m.StartDate, &m.EndDate, &stages,
		&m.FinishedOn, &m.RemindersEnabled, &m.ReminderPlanID, &m.VetVisitID, &m.Note, &m.DeletedAt, &m.CreatedAt)
	if err != nil {
		return m, err
	}
	if len(stages) > 0 {
		if err := json.Unmarshal(stages, &m.Stages); err != nil {
			return m, err
		}
	}
	return m, nil
}

func queryMedications(exec dbExecutor, query string, args ...any) ([]models.MedicationDB, error) {
	rows, err := exec.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.MedicationDB
	for rows.Next() {
		m, err := scanMedication(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

// GetMedicationsByPetID возвращает все неудалённые лекарства питомца без
// пагинации: порядок списка зависит от вычисляемого ближайшего приёма.
func GetMedicationsByPetID(petID uuid.UUID) ([]models.MedicationDB, error) {
	return queryMedications(DB, `
		SELECT `+medicationColumns+`
		FROM medication m
		WHERE m.pet_id = $1 AND m.deleted_at IS NULL
		ORDER BY m.created_at DESC, m.id
	`, petID)
}

// GetMedicationsByIDsWith возвращает неудалённые лекарства по id.
func GetMedicationsByIDsWith(exec dbExecutor, ids []uuid.UUID) (map[uuid.UUID]models.MedicationDB, error) {
	result := make(map[uuid.UUID]models.MedicationDB, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	items, err := queryMedications(exec, `
		SELECT `+medicationColumns+`
		FROM medication m
		WHERE m.id = ANY($1) AND m.deleted_at IS NULL
	`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	for _, m := range items {
		result[m.ID] = m
	}
	return result, nil
}

func GetMedicationByIDForUpdate(id uuid.UUID) (*models.MedicationDB, error) {
	return GetMedicationByIDWith(DB, id, false)
}

// GetMedicationByIDWith читает неудалённое лекарство; lock=true блокирует
// строку до конца транзакции.
func GetMedicationByIDWith(exec dbExecutor, id uuid.UUID, lock bool) (*models.MedicationDB, error) {
	query := `SELECT ` + medicationColumns + ` FROM medication m WHERE m.id = $1 AND m.deleted_at IS NULL`
	if lock {
		query += ` FOR UPDATE OF m`
	}
	m, err := scanMedication(exec.QueryRow(query, id).Scan)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// GetMedicationPetIDIncludingDeletedWith возвращает питомца лекарства, в том
// числе мягко удалённого лекарства.
func GetMedicationPetIDIncludingDeletedWith(exec dbExecutor, id uuid.UUID) (uuid.UUID, error) {
	var petID uuid.UUID
	err := exec.QueryRow(`SELECT pet_id FROM medication WHERE id = $1`, id).Scan(&petID)
	return petID, err
}

// MedicationUpdate — изменения строки medication; nil-поле не меняется.
// Schedule заменяет схему приёма целиком.
type MedicationUpdate struct {
	Name             *string
	Dosage           *string
	Schedule         *models.MedicationSchedule
	FinishedOn       *sql.NullTime
	RemindersEnabled *bool
	VetVisitID       *uuid.NullUUID
	Note             *sql.NullString
}

// UpdateMedicationWith обновляет только заданные поля. reminder_plan_id
// меняется только SetMedicationReminderPlanIDWith.
func UpdateMedicationWith(exec dbExecutor, id uuid.UUID, upd MedicationUpdate) error {
	var set updateSet
	if upd.Name != nil {
		set.add("name", *upd.Name)
	}
	if upd.Dosage != nil {
		set.add("dosage", *upd.Dosage)
	}
	if upd.Schedule != nil {
		stages, err := medicationStagesToNullString(*upd.Schedule)
		if err != nil {
			return err
		}
		set.add("as_needed", upd.Schedule.AsNeeded)
		set.add("start_date", upd.Schedule.StartDate)
		set.add("end_date", upd.Schedule.EndDate)
		set.add("stages", stages)
	}
	if upd.FinishedOn != nil {
		set.add("finished_on", *upd.FinishedOn)
	}
	if upd.RemindersEnabled != nil {
		set.add("reminders_enabled", *upd.RemindersEnabled)
	}
	if upd.VetVisitID != nil {
		set.add("vet_visit_id", *upd.VetVisitID)
	}
	if upd.Note != nil {
		set.add("note", *upd.Note)
	}
	return set.exec(exec, "medication", id)
}

// SetMedicationReminderPlanIDWith записывает ссылку лекарства на настройки
// набора напоминаний (Valid=false — набора нет).
func SetMedicationReminderPlanIDWith(exec dbExecutor, id uuid.UUID, planID uuid.NullUUID) error {
	_, err := exec.Exec(`UPDATE medication SET reminder_plan_id = $1 WHERE id = $2`, planID, id)
	return err
}

// DisableMedicationRemindersByPetWith сбрасывает reminders_enabled лекарств
// питомца: их наборы напоминаний удаляются вместе со связями питомца
// (удаление и передача питомца), а не исчерпываются.
func DisableMedicationRemindersByPetWith(exec dbExecutor, petID uuid.UUID) error {
	_, err := exec.Exec(`UPDATE medication SET reminders_enabled = false WHERE pet_id = $1 AND reminders_enabled`, petID)
	return err
}

// LockReminderSetWith блокирует настройки набора напоминаний лекарства до конца
// транзакции; found=false — их уже нет. Доступ проверяется по питомцу самого
// лекарства, поэтому видимость настроек здесь не учитывается.
func LockReminderSetWith(exec dbExecutor, planID uuid.UUID) (found bool, err error) {
	var id uuid.UUID
	err = exec.QueryRow(`SELECT id FROM reminder_plan WHERE id = $1 FOR UPDATE`, planID).Scan(&id)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// SoftDeleteMedicationWith мягко удаляет лекарство.
func SoftDeleteMedicationWith(exec dbExecutor, id uuid.UUID) error {
	return softDeleteByID(exec, "medication", id)
}

func CheckMedicationFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("medication", id, userID)
}

// ReminderSetStats — состояние набора напоминаний.
type ReminderSetStats struct {
	// Remaining — незавершённые напоминания с моментом в будущем.
	Remaining int
	// Latest — момент самого позднего созданного напоминания в любом статусе.
	Latest time.Time
}

// GetReminderSetStatsWith возвращает состояние наборов напоминаний planIDs
// относительно now.
func GetReminderSetStatsWith(exec dbExecutor, planIDs []uuid.UUID, now time.Time) (map[uuid.UUID]ReminderSetStats, error) {
	result := make(map[uuid.UUID]ReminderSetStats, len(planIDs))
	if len(planIDs) == 0 {
		return result, nil
	}
	rows, err := exec.Query(`
		SELECT plan_id, COUNT(*) FILTER (WHERE closed_at IS NULL AND remind_at > $2), MAX(remind_at)
		FROM reminder
		WHERE plan_id = ANY($1)
		GROUP BY plan_id
	`, pq.Array(planIDs), now.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var planID uuid.UUID
		var stats ReminderSetStats
		if err := rows.Scan(&planID, &stats.Remaining, &stats.Latest); err != nil {
			return nil, err
		}
		result[planID] = stats
	}
	return result, rows.Err()
}

// ListOpenReminderMomentsWith возвращает моменты незавершённых напоминаний
// настроек planIDs.
func ListOpenReminderMomentsWith(exec dbExecutor, planIDs []uuid.UUID) (map[uuid.UUID][]time.Time, error) {
	result := make(map[uuid.UUID][]time.Time, len(planIDs))
	if len(planIDs) == 0 {
		return result, nil
	}
	rows, err := exec.Query(`
		SELECT plan_id, remind_at FROM reminder WHERE plan_id = ANY($1) AND closed_at IS NULL
	`, pq.Array(planIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var planID uuid.UUID
		var at time.Time
		if err := rows.Scan(&planID, &at); err != nil {
			return nil, err
		}
		result[planID] = append(result[planID], at)
	}
	return result, rows.Err()
}

// IntakeStats — факты приёма одного лекарства.
type IntakeStats struct {
	// Last — момент последнего неудалённого факта приёма.
	Last time.Time
	// InDay — число неудалённых фактов приёма в пределах переданных суток.
	InDay int
}

// GetIntakeStats возвращает сведения о неудалённых фактах приёма каждого
// лекарства; сутки — полуинтервал [dayStart, dayEnd). Лекарств без фактов в
// результате нет.
func GetIntakeStats(medicationIDs []uuid.UUID, dayStart, dayEnd time.Time) (map[uuid.UUID]IntakeStats, error) {
	result := make(map[uuid.UUID]IntakeStats, len(medicationIDs))
	if len(medicationIDs) == 0 {
		return result, nil
	}
	rows, err := DB.Query(`
		SELECT medication_id, MAX(date_time),
		       COUNT(*) FILTER (WHERE date_time >= $2 AND date_time < $3)
		FROM event
		WHERE medication_id = ANY($1) AND type = 'medication' AND deleted_at IS NULL
		GROUP BY medication_id
	`, pq.Array(medicationIDs), dayStart, dayEnd)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var stats IntakeStats
		if err := rows.Scan(&id, &stats.Last, &stats.InDay); err != nil {
			return nil, err
		}
		result[id] = stats
	}
	return result, rows.Err()
}
