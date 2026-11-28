// Заболевания: строки disease и история состояний disease_state_change.
package database

import (
	"database/sql"
	"fmt"
	"myauthservice/models"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// DiseaseInsert — поля вставляемой строки disease.
type DiseaseInsert struct {
	PetID          uuid.UUID
	UserID         string
	Name           string
	DiagnosedDate  time.Time
	Status         string
	IsChronic      bool
	ResolvedDate   sql.NullTime
	Note           sql.NullString
	IdempotencyKey string
}

// InsertDiseaseWith вставляет заболевание без истории: записи истории
// добавляет AddDiseaseStateWith в той же транзакции.
func InsertDiseaseWith(exec dbExecutor, d DiseaseInsert) (uuid.UUID, error) {
	var id uuid.UUID
	err := exec.QueryRow(`
		INSERT INTO disease (pet_id, name, diagnosed_date, status, is_chronic, resolved_date, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id
	`, d.PetID, d.Name, d.DiagnosedDate, d.Status, d.IsChronic, d.ResolvedDate, d.Note,
		idempotencyKeyToNullString(d.IdempotencyKey), d.UserID).Scan(&id)
	return id, err
}

// AddDiseaseStateWith добавляет запись истории состояний. Время записи берётся
// из clock_timestamp(): у записей одной транзакции с одной датой сохраняется
// порядок добавления.
func AddDiseaseStateWith(exec dbExecutor, diseaseID uuid.UUID, status string, date time.Time) error {
	_, err := exec.Exec(`
		INSERT INTO disease_state_change (disease_id, status, date, created_at)
		VALUES ($1, $2, $3, clock_timestamp())
	`, diseaseID, status, date)
	return err
}

// GetDiseaseHistoryWith возвращает историю состояний заболеваний по
// возрастанию даты.
func GetDiseaseHistoryWith(exec dbExecutor, diseaseIDs []uuid.UUID) (map[uuid.UUID][]models.DiseaseStateChange, error) {
	history := make(map[uuid.UUID][]models.DiseaseStateChange, len(diseaseIDs))
	if len(diseaseIDs) == 0 {
		return history, nil
	}
	rows, err := exec.Query(`
		SELECT disease_id, status, date FROM disease_state_change
		WHERE disease_id = ANY($1)
		ORDER BY disease_id, date, created_at, id
	`, pq.Array(diseaseIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var diseaseID uuid.UUID
		var status string
		var date time.Time
		if err := rows.Scan(&diseaseID, &status, &date); err != nil {
			return nil, err
		}
		history[diseaseID] = append(history[diseaseID], models.DiseaseStateChange{Status: status, Date: date.Format("2006-01-02")})
	}
	return history, rows.Err()
}

const diseaseColumns = `id, pet_id, name, diagnosed_date, status, is_chronic, resolved_date, note, deleted_at`

func scanDisease(scan func(dest ...any) error) (models.DiseaseDB, error) {
	var d models.DiseaseDB
	err := scan(&d.ID, &d.PetID, &d.Name, &d.DiagnosedDate, &d.Status, &d.IsChronic, &d.ResolvedDate, &d.Note, &d.DeletedAt)
	return d, err
}

// GetDiseasesByPetID возвращает неудалённые заболевания питомца по дате
// диагноза по убыванию.
func GetDiseasesByPetID(petID uuid.UUID, limit, offset int) ([]models.DiseaseDB, error) {
	rows, err := DB.Query(`
		SELECT `+diseaseColumns+`
		FROM disease
		WHERE pet_id = $1 AND deleted_at IS NULL
		ORDER BY diagnosed_date DESC, created_at DESC, id
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.DiseaseDB
	for rows.Next() {
		d, err := scanDisease(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func GetDiseaseByIDForUpdate(id uuid.UUID) (*models.DiseaseDB, error) {
	return GetDiseaseByIDWith(DB, id, false)
}

// GetDiseaseByIDWith читает неудалённое заболевание; lock=true блокирует
// строку до конца транзакции.
func GetDiseaseByIDWith(exec dbExecutor, id uuid.UUID, lock bool) (*models.DiseaseDB, error) {
	query := `SELECT ` + diseaseColumns + ` FROM disease WHERE id = $1 AND deleted_at IS NULL`
	if lock {
		query += ` FOR UPDATE`
	}
	d, err := scanDisease(exec.QueryRow(query, id).Scan)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// DiseaseUpdate — изменения строки disease; nil-поле не меняется.
type DiseaseUpdate struct {
	Name          *string
	DiagnosedDate *time.Time
	Status        *string
	IsChronic     *bool
	ResolvedDate  *sql.NullTime
	Note          *sql.NullString
}

// UpdateDiseaseWith обновляет только заданные поля.
func UpdateDiseaseWith(exec dbExecutor, id uuid.UUID, upd DiseaseUpdate) error {
	var set updateSet
	if upd.Name != nil {
		set.add("name", *upd.Name)
	}
	if upd.DiagnosedDate != nil {
		set.add("diagnosed_date", *upd.DiagnosedDate)
	}
	if upd.Status != nil {
		set.add("status", *upd.Status)
	}
	if upd.IsChronic != nil {
		set.add("is_chronic", *upd.IsChronic)
	}
	if upd.ResolvedDate != nil {
		set.add("resolved_date", *upd.ResolvedDate)
	}
	if upd.Note != nil {
		set.add("note", *upd.Note)
	}
	return set.exec(exec, "disease", id)
}

func SoftDeleteDisease(id uuid.UUID) error {
	return softDeleteByID(DB, "disease", id)
}

func CheckDiseaseFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("disease", id, userID)
}

// updateSet собирает SET частичного UPDATE по id. Имена столбцов и таблиц
// задаются только кодом этого пакета.
type updateSet struct {
	columns []string
	args    []any
}

func (s *updateSet) add(column string, value any) {
	s.args = append(s.args, value)
	s.columns = append(s.columns, fmt.Sprintf("%s = $%d", column, len(s.args)))
}

func (s *updateSet) exec(exec dbExecutor, table string, id uuid.UUID) error {
	if len(s.columns) == 0 {
		return nil
	}
	args := append(s.args, id)
	query := fmt.Sprintf(`UPDATE %s SET %s WHERE id = $%d`, table, strings.Join(s.columns, ", "), len(args))
	_, err := exec.Exec(query, args...)
	return err
}
