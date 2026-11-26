// Ветпаспорт (медкарта питомца): SQL-слой для 5 pet_id-scoped сущностей —
// Vaccination, Disease, VetVisit, Allergy, Medication. Паттерн 1-в-1
// повторяет database/event.go: soft-delete через deleted_at, списки
// сортированы по "основной" дате по убыванию с пагинацией limit/offset,
// ownership-проверка для generic-механизма файлов сущностей (см.
// handlers/files.go) через Check<Entity>FileOwnership.
package database

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"myauthservice/models"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// ---------------------------------------------------------------------------
// Idempotency-Key создания (общий для всех 5 сущностей).
// ---------------------------------------------------------------------------

// VetPassportTable — имя таблицы сущности ветпаспорта. Отдельный тип (а не
// произвольная строка) нужен, потому что имя таблицы подставляется в текст
// SQL: допустимы только константы ниже.
type VetPassportTable string

const (
	VaccinationTable VetPassportTable = "vaccination"
	DiseaseTable     VetPassportTable = "disease"
	VetVisitTable    VetPassportTable = "vet_visit"
	AllergyTable     VetPassportTable = "allergy"
	MedicationTable  VetPassportTable = "medication"
)

// idempotencyKeyToNullString: пустая строка означает "заголовок
// Idempotency-Key не передан" (NULL в БД) — как в insertEventWith.
func idempotencyKeyToNullString(idempotencyKey string) sql.NullString {
	if idempotencyKey == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: idempotencyKey, Valid: true}
}

// GetVetPassportEntityIDByIdempotencyKey ищет запись сущности ветпаспорта
// питомца по ранее использованному Idempotency-Key. Возвращает
// sql.ErrNoRows, если такой записи нет. Мягко удалённые записи НЕ
// отфильтровываются: уникальный индекс (pet_id, idempotency_key) покрывает и
// их, поэтому удаление не освобождает ключ — повтор с тем же ключом
// возвращает id прежней записи, а не падает на вставке.
func GetVetPassportEntityIDByIdempotencyKey(table VetPassportTable, petID uuid.UUID, idempotencyKey string) (uuid.UUID, error) {
	var id uuid.UUID
	err := DB.QueryRow(
		fmt.Sprintf(`SELECT id FROM %s WHERE pet_id = $1 AND idempotency_key = $2`, table),
		petID, idempotencyKey,
	).Scan(&id)
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// ---------------------------------------------------------------------------
// Vaccination
// ---------------------------------------------------------------------------

// VaccinationInsert — поля вставляемой строки vaccination. NextPlanID при
// создании обычно пуст: id прививки нужен настройкам как source_id, поэтому
// ссылка записывается отдельно (SetVaccinationLinksWith); при переносе
// локальных данных настройки уже существуют и ссылка задаётся сразу.
type VaccinationInsert struct {
	PetID               uuid.UUID
	UserID              string
	Name                string
	AdministeredDate    time.Time
	AdministeredTime    sql.NullString
	NextDate            sql.NullTime
	CompletedAt         sql.NullTime
	CompletedOn         sql.NullTime
	PreviousID          uuid.NullUUID
	Manufacturer        sql.NullString
	BatchNumber         sql.NullString
	BatchExpiresOn      sql.NullTime
	Clinic              sql.NullString
	Veterinarian        sql.NullString
	AdministeredEventID uuid.NullUUID
	NextPlanID          uuid.NullUUID
	IdempotencyKey      string
}

// InsertVaccinationWith вставляет прививку на произвольном dbExecutor
// (обычно — внутри транзакции создания, где вместе с ней создаются факт на
// дату введения и настройки напоминания, либо внутри транзакции переноса
// локальных данных, см. ImportLocalData).
func InsertVaccinationWith(exec dbExecutor, v VaccinationInsert) (uuid.UUID, error) {
	var newID uuid.UUID
	err := exec.QueryRow(`
		INSERT INTO vaccination (pet_id, name, administered_date, administered_time, next_date, completed_at, completed_on,
		                         previous_vaccination_id, manufacturer, batch_number, batch_expires_on, clinic, veterinarian,
		                         administered_event_id, next_plan_id, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4::time, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING id
	`, v.PetID, v.Name, v.AdministeredDate, v.AdministeredTime, v.NextDate, v.CompletedAt, v.CompletedOn,
		v.PreviousID, v.Manufacturer, v.BatchNumber, v.BatchExpiresOn, v.Clinic, v.Veterinarian,
		v.AdministeredEventID, v.NextPlanID, idempotencyKeyToNullString(v.IdempotencyKey), v.UserID).Scan(&newID)
	if err != nil {
		log.Println("InsertVaccination error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

// vaccinationColumns — столбцы прививки в порядке scanVaccination (строка
// vaccination имеет алиас v): время суток отдаётся строкой 'HH24:MI';
// previous_vaccination_id не отдаётся, если предыдущая мягко удалена;
// has_successor — есть неудалённое продолжение; время и повтор напоминания на
// следующую дату берутся из его настроек.
const vaccinationColumns = `v.id, v.pet_id, v.name, v.administered_date, to_char(v.administered_time, 'HH24:MI'), v.next_date,
	v.completed_at, v.completed_on,
	(SELECT prev.id FROM vaccination prev WHERE prev.id = v.previous_vaccination_id AND prev.deleted_at IS NULL),
	EXISTS (SELECT 1 FROM vaccination succ WHERE succ.previous_vaccination_id = v.id AND succ.deleted_at IS NULL),
	v.manufacturer, v.batch_number, v.batch_expires_on, v.clinic, v.veterinarian,
	v.administered_event_id, v.next_plan_id,
	(SELECT left(np.times[1], 5) FROM reminder_plan np WHERE np.id = v.next_plan_id),
	(SELECT np.repeat_interval_days FROM reminder_plan np WHERE np.id = v.next_plan_id),
	v.deleted_at`

func scanVaccination(scan func(dest ...any) error) (models.VaccinationDB, error) {
	var v models.VaccinationDB
	err := scan(&v.ID, &v.PetID, &v.Name, &v.AdministeredDate, &v.AdministeredTime, &v.NextDate,
		&v.CompletedAt, &v.CompletedOn, &v.PreviousVaccinationID, &v.HasSuccessor,
		&v.Manufacturer, &v.BatchNumber, &v.BatchExpiresOn, &v.Clinic, &v.Veterinarian,
		&v.AdministeredEventID, &v.NextPlanID, &v.NextReminderTime, &v.NextReminderRepeatDays, &v.DeletedAt)
	return v, err
}

// GetVaccinationsByPetID возвращает неудалённые прививки питомца: сначала с
// ближайшей next_date, затем без next_date — по administered_date по
// убыванию.
func GetVaccinationsByPetID(petID uuid.UUID, limit, offset int) ([]models.VaccinationDB, error) {
	rows, err := DB.Query(`
		SELECT `+vaccinationColumns+`
		FROM vaccination v
		WHERE v.pet_id = $1 AND v.deleted_at IS NULL
		ORDER BY v.next_date ASC NULLS LAST, v.administered_date DESC, v.created_at DESC
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.VaccinationDB
	for rows.Next() {
		v, err := scanVaccination(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func GetVaccinationByIDForUpdate(id uuid.UUID) (*models.VaccinationDB, error) {
	return GetVaccinationByIDWith(DB, id, false)
}

// GetVaccinationByIDWith — GetVaccinationByIDForUpdate на произвольном
// dbExecutor; lock=true блокирует строку до конца транзакции.
func GetVaccinationByIDWith(exec dbExecutor, id uuid.UUID, lock bool) (*models.VaccinationDB, error) {
	query := `
		SELECT ` + vaccinationColumns + `
		FROM vaccination v
		WHERE v.id = $1 AND v.deleted_at IS NULL`
	if lock {
		query += ` FOR UPDATE OF v`
	}
	v, err := scanVaccination(exec.QueryRow(query, id).Scan)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// VaccinationChainLink — звено цепочки связанных вакцинаций: питомец записи и
// её предыдущая вакцинация (без учёта мягкого удаления предыдущей).
type VaccinationChainLink struct {
	PetID      uuid.UUID
	PreviousID uuid.NullUUID
}

// GetVaccinationChainLinkWith читает звено цепочки неудалённой вакцинации;
// sql.ErrNoRows — вакцинации нет либо она мягко удалена.
func GetVaccinationChainLinkWith(exec dbExecutor, id uuid.UUID) (VaccinationChainLink, error) {
	var link VaccinationChainLink
	err := exec.QueryRow(`
		SELECT pet_id, previous_vaccination_id FROM vaccination WHERE id = $1 AND deleted_at IS NULL
	`, id).Scan(&link.PetID, &link.PreviousID)
	return link, err
}

// HasVaccinationSuccessorWith сообщает, что у вакцинации previousID есть
// неудалённая вакцинация-продолжение, отличная от exceptID (uuid.Nil — любая).
func HasVaccinationSuccessorWith(exec dbExecutor, previousID, exceptID uuid.UUID) (bool, error) {
	var exists bool
	err := exec.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM vaccination
			WHERE previous_vaccination_id = $1 AND deleted_at IS NULL AND id <> $2
		)
	`, previousID, exceptID).Scan(&exists)
	return exists, err
}

// ListVaccinationExtraPlansWith возвращает настройки дополнительных
// напоминаний прививок: настройки с source = vaccination_extra и source_id из
// vaccinationIDs. Порядок — по
// прививке, затем по возрастанию момента (дата, время суток). lock=true
// блокирует строки настроек до конца транзакции.
func ListVaccinationExtraPlansWith(exec dbExecutor, vaccinationIDs []uuid.UUID, lock bool) ([]models.ReminderPlanDB, error) {
	if len(vaccinationIDs) == 0 {
		return nil, nil
	}
	query := `
		SELECT ` + reminderPlanColumns + `
		FROM reminder_plan p
		WHERE p.source = 'vaccination_extra' AND p.source_id = ANY($1)
		ORDER BY p.source_id, p.start_date, p.times[1], p.id`
	if lock {
		query += ` FOR UPDATE OF p`
	}
	rows, err := exec.Query(query, pq.Array(vaccinationIDs))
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

// VaccinationUpdate — изменения строки vaccination при PATCH; nil-поле не
// меняется. Для nullable-полей значение с Valid=false очищает столбец.
type VaccinationUpdate struct {
	Name             *string
	AdministeredDate *time.Time
	// AdministeredTime — итоговое administered_time ('HH:MM' либо NULL).
	AdministeredTime *sql.NullString
	NextDate         *sql.NullTime
	CompletedAt      *sql.NullTime
	CompletedOn      *sql.NullTime
	PreviousID       *uuid.NullUUID
	Manufacturer     *sql.NullString
	BatchNumber      *sql.NullString
	BatchExpiresOn   *sql.NullTime
	Clinic           *sql.NullString
	Veterinarian     *sql.NullString
	// AdministeredEventID/NextPlanID — non-nil только когда PATCH создал,
	// заменил либо убрал связанную запись (в том числе Valid=false — очистить
	// ссылку).
	AdministeredEventID *uuid.NullUUID
	NextPlanID          *uuid.NullUUID
}

// UpdateVaccinationWith обновляет только заданные поля.
func UpdateVaccinationWith(exec dbExecutor, id uuid.UUID, upd VaccinationUpdate) error {
	setParts := []string{}
	args := []any{}
	add := func(field string, value any) {
		args = append(args, value)
		setParts = append(setParts, field+" = $"+strconv.Itoa(len(args)))
	}

	if upd.Name != nil {
		add("name", *upd.Name)
	}
	if upd.AdministeredDate != nil {
		add("administered_date", *upd.AdministeredDate)
	}
	if upd.AdministeredTime != nil {
		add("administered_time", *upd.AdministeredTime)
	}
	if upd.NextDate != nil {
		add("next_date", *upd.NextDate)
	}
	if upd.CompletedAt != nil {
		add("completed_at", *upd.CompletedAt)
	}
	if upd.CompletedOn != nil {
		add("completed_on", *upd.CompletedOn)
	}
	if upd.PreviousID != nil {
		add("previous_vaccination_id", *upd.PreviousID)
	}
	if upd.Manufacturer != nil {
		add("manufacturer", *upd.Manufacturer)
	}
	if upd.BatchNumber != nil {
		add("batch_number", *upd.BatchNumber)
	}
	if upd.BatchExpiresOn != nil {
		add("batch_expires_on", *upd.BatchExpiresOn)
	}
	if upd.Clinic != nil {
		add("clinic", *upd.Clinic)
	}
	if upd.Veterinarian != nil {
		add("veterinarian", *upd.Veterinarian)
	}
	if upd.AdministeredEventID != nil {
		add("administered_event_id", *upd.AdministeredEventID)
	}
	if upd.NextPlanID != nil {
		add("next_plan_id", *upd.NextPlanID)
	}

	if len(setParts) == 0 {
		return nil
	}

	args = append(args, id)
	query := fmt.Sprintf(`UPDATE vaccination SET %s WHERE id = $%d`, strings.Join(setParts, ", "), len(args))
	_, err := exec.Exec(query, args...)
	return err
}

// SetVaccinationLinksWith записывает ссылки прививки на связанные записи
// (факт на дату введения и настройки напоминания); Valid=false очищает
// ссылку.
func SetVaccinationLinksWith(exec dbExecutor, id uuid.UUID, administeredEventID, nextPlanID uuid.NullUUID) error {
	_, err := exec.Exec(`UPDATE vaccination SET administered_event_id = $1, next_plan_id = $2 WHERE id = $3`,
		administeredEventID, nextPlanID, id)
	return err
}

// SetVaccinationNextDateWith записывает next_date прививки: дата следующей
// вакцинации, перенесённая из календаря («Изменить все» напоминания на
// следующую вакцинацию). Заданная next_date делает завершённую прививку снова
// активной.
func SetVaccinationNextDateWith(exec dbExecutor, id uuid.UUID, nextDate time.Time) error {
	_, err := exec.Exec(`UPDATE vaccination SET next_date = $1, completed_at = NULL, completed_on = NULL WHERE id = $2`,
		nextDate, id)
	return err
}

// CompleteVaccinationWith завершает прививку: очищает next_date и
// next_plan_id, записывает момент завершения и дату фактического выполнения
// (отметка «выполнено», отметка в Ветпаспорте, связывание с новой
// вакцинацией).
func CompleteVaccinationWith(exec dbExecutor, id uuid.UUID, completedAt time.Time, completedOn time.Time) error {
	_, err := exec.Exec(`
		UPDATE vaccination SET next_date = NULL, next_plan_id = NULL, completed_at = $1, completed_on = $2 WHERE id = $3
	`, completedAt.UTC(), completedOn, id)
	return err
}

func SoftDeleteVaccination(id uuid.UUID) error {
	return softDeleteByID(DB, "vaccination", id)
}

// SoftDeleteVaccinationWith — SoftDeleteVaccination на произвольном
// dbExecutor.
func SoftDeleteVaccinationWith(exec dbExecutor, id uuid.UUID) error {
	return softDeleteByID(exec, "vaccination", id)
}

// CheckVaccinationFileOwnership — правило доступа для owner_type =
// "vaccination_file" (см. handlers/files.go): прививка не удалена, её питомец
// не удалён и доступен userID; операции с файлами требуют роль owner или full.
func CheckVaccinationFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("vaccination", id, userID)
}

// ---------------------------------------------------------------------------
// Disease
// ---------------------------------------------------------------------------

func InsertDisease(petID uuid.UUID, userID string, req models.CreateDiseaseRequest, idempotencyKey string) (uuid.UUID, error) {
	return insertDiseaseWith(DB, petID, userID, req, idempotencyKey)
}

func insertDiseaseWith(exec dbExecutor, petID uuid.UUID, userID string, req models.CreateDiseaseRequest, idempotencyKey string) (uuid.UUID, error) {
	diagnosedDate, err := time.Parse("2006-01-02", req.DiagnosedDate)
	if err != nil {
		return uuid.Nil, err
	}
	var newID uuid.UUID
	err = exec.QueryRow(`
		INSERT INTO disease (pet_id, name, diagnosed_date, status, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id
	`, petID, req.Name, diagnosedDate, req.Status, req.Note, idempotencyKeyToNullString(idempotencyKey), userID).Scan(&newID)
	if err != nil {
		log.Println("InsertDisease error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

func GetDiseasesByPetID(petID uuid.UUID, limit, offset int) ([]models.DiseaseDB, error) {
	rows, err := DB.Query(`
		SELECT id, pet_id, name, diagnosed_date, status, note, deleted_at
		FROM disease
		WHERE pet_id = $1 AND deleted_at IS NULL
		ORDER BY diagnosed_date DESC
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.DiseaseDB
	for rows.Next() {
		var d models.DiseaseDB
		if err := rows.Scan(&d.ID, &d.PetID, &d.Name, &d.DiagnosedDate, &d.Status, &d.Note, &d.DeletedAt); err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func GetDiseaseByIDForUpdate(id uuid.UUID) (*models.DiseaseDB, error) {
	var d models.DiseaseDB
	err := DB.QueryRow(`
		SELECT id, pet_id, name, diagnosed_date, status, note, deleted_at
		FROM disease
		WHERE id = $1 AND deleted_at IS NULL
	`, id).Scan(&d.ID, &d.PetID, &d.Name, &d.DiagnosedDate, &d.Status, &d.Note, &d.DeletedAt)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func UpdateDisease(id uuid.UUID, req models.UpdateDiseaseRequest) error {
	setParts := []string{}
	args := []any{}
	argID := 1
	add := func(field string, value any) {
		setParts = append(setParts, field+" = $"+strconv.Itoa(argID))
		args = append(args, value)
		argID++
	}

	if req.Name != nil {
		add("name", *req.Name)
	}
	if req.DiagnosedDate != nil {
		t, err := time.Parse("2006-01-02", *req.DiagnosedDate)
		if err != nil {
			return err
		}
		add("diagnosed_date", t)
	}
	if req.Status != nil {
		add("status", *req.Status)
	}
	if req.Note != nil {
		if *req.Note == "" {
			add("note", sql.NullString{Valid: false})
		} else {
			add("note", sql.NullString{String: *req.Note, Valid: true})
		}
	}

	if len(setParts) == 0 {
		return nil
	}

	query := fmt.Sprintf(`UPDATE disease SET %s WHERE id = $%d`, strings.Join(setParts, ", "), argID)
	args = append(args, id)
	_, err := DB.Exec(query, args...)
	return err
}

func SoftDeleteDisease(id uuid.UUID) error {
	return softDeleteByID(DB, "disease", id)
}

func CheckDiseaseFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("disease", id, userID)
}

// ---------------------------------------------------------------------------
// VetVisit
// ---------------------------------------------------------------------------

func InsertVetVisit(petID uuid.UUID, userID string, req models.CreateVetVisitRequest, idempotencyKey string) (uuid.UUID, error) {
	return insertVetVisitWith(DB, petID, userID, req, idempotencyKey)
}

func insertVetVisitWith(exec dbExecutor, petID uuid.UUID, userID string, req models.CreateVetVisitRequest, idempotencyKey string) (uuid.UUID, error) {
	visitDate, err := time.Parse("2006-01-02", req.VisitDate)
	if err != nil {
		return uuid.Nil, err
	}
	var newID uuid.UUID
	err = exec.QueryRow(`
		INSERT INTO vet_visit (pet_id, visit_date, reason, clinic, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id
	`, petID, visitDate, req.Reason, req.Clinic, req.Note, idempotencyKeyToNullString(idempotencyKey), userID).Scan(&newID)
	if err != nil {
		log.Println("InsertVetVisit error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

func GetVetVisitsByPetID(petID uuid.UUID, limit, offset int) ([]models.VetVisitDB, error) {
	rows, err := DB.Query(`
		SELECT id, pet_id, visit_date, reason, clinic, note, deleted_at
		FROM vet_visit
		WHERE pet_id = $1 AND deleted_at IS NULL
		ORDER BY visit_date DESC
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.VetVisitDB
	for rows.Next() {
		var v models.VetVisitDB
		if err := rows.Scan(&v.ID, &v.PetID, &v.VisitDate, &v.Reason, &v.Clinic, &v.Note, &v.DeletedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func GetVetVisitByIDForUpdate(id uuid.UUID) (*models.VetVisitDB, error) {
	var v models.VetVisitDB
	err := DB.QueryRow(`
		SELECT id, pet_id, visit_date, reason, clinic, note, deleted_at
		FROM vet_visit
		WHERE id = $1 AND deleted_at IS NULL
	`, id).Scan(&v.ID, &v.PetID, &v.VisitDate, &v.Reason, &v.Clinic, &v.Note, &v.DeletedAt)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func UpdateVetVisit(id uuid.UUID, req models.UpdateVetVisitRequest) error {
	setParts := []string{}
	args := []any{}
	argID := 1
	add := func(field string, value any) {
		setParts = append(setParts, field+" = $"+strconv.Itoa(argID))
		args = append(args, value)
		argID++
	}

	if req.VisitDate != nil {
		t, err := time.Parse("2006-01-02", *req.VisitDate)
		if err != nil {
			return err
		}
		add("visit_date", t)
	}
	if req.Reason != nil {
		add("reason", *req.Reason)
	}
	if req.Clinic != nil {
		if *req.Clinic == "" {
			add("clinic", sql.NullString{Valid: false})
		} else {
			add("clinic", sql.NullString{String: *req.Clinic, Valid: true})
		}
	}
	if req.Note != nil {
		if *req.Note == "" {
			add("note", sql.NullString{Valid: false})
		} else {
			add("note", sql.NullString{String: *req.Note, Valid: true})
		}
	}

	if len(setParts) == 0 {
		return nil
	}

	query := fmt.Sprintf(`UPDATE vet_visit SET %s WHERE id = $%d`, strings.Join(setParts, ", "), argID)
	args = append(args, id)
	_, err := DB.Exec(query, args...)
	return err
}

func SoftDeleteVetVisit(id uuid.UUID) error {
	return softDeleteByID(DB, "vet_visit", id)
}

func CheckVetVisitFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("vet_visit", id, userID)
}

// ---------------------------------------------------------------------------
// Allergy
// ---------------------------------------------------------------------------

func InsertAllergy(petID uuid.UUID, userID string, req models.CreateAllergyRequest, idempotencyKey string) (uuid.UUID, error) {
	return insertAllergyWith(DB, petID, userID, req, idempotencyKey)
}

func insertAllergyWith(exec dbExecutor, petID uuid.UUID, userID string, req models.CreateAllergyRequest, idempotencyKey string) (uuid.UUID, error) {
	var detectedDate sql.NullTime
	if req.DetectedDate != nil {
		t, err := time.Parse("2006-01-02", *req.DetectedDate)
		if err != nil {
			return uuid.Nil, err
		}
		detectedDate = sql.NullTime{Time: t, Valid: true}
	}
	var newID uuid.UUID
	err := exec.QueryRow(`
		INSERT INTO allergy (pet_id, allergen, reaction, detected_date, severity, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id
	`, petID, req.Allergen, req.Reaction, detectedDate, req.Severity, req.Note, idempotencyKeyToNullString(idempotencyKey), userID).Scan(&newID)
	if err != nil {
		log.Println("InsertAllergy error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

func GetAllergiesByPetID(petID uuid.UUID, limit, offset int) ([]models.AllergyDB, error) {
	rows, err := DB.Query(`
		SELECT id, pet_id, allergen, reaction, detected_date, severity, note, deleted_at
		FROM allergy
		WHERE pet_id = $1 AND deleted_at IS NULL
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3
	`, petID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.AllergyDB
	for rows.Next() {
		var a models.AllergyDB
		if err := rows.Scan(&a.ID, &a.PetID, &a.Allergen, &a.Reaction, &a.DetectedDate, &a.Severity, &a.Note, &a.DeletedAt); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func GetAllergyByIDForUpdate(id uuid.UUID) (*models.AllergyDB, error) {
	var a models.AllergyDB
	err := DB.QueryRow(`
		SELECT id, pet_id, allergen, reaction, detected_date, severity, note, deleted_at
		FROM allergy
		WHERE id = $1 AND deleted_at IS NULL
	`, id).Scan(&a.ID, &a.PetID, &a.Allergen, &a.Reaction, &a.DetectedDate, &a.Severity, &a.Note, &a.DeletedAt)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func UpdateAllergy(id uuid.UUID, req models.UpdateAllergyRequest) error {
	setParts := []string{}
	args := []any{}
	argID := 1
	add := func(field string, value any) {
		setParts = append(setParts, field+" = $"+strconv.Itoa(argID))
		args = append(args, value)
		argID++
	}

	if req.Allergen != nil {
		add("allergen", *req.Allergen)
	}
	if req.Reaction != nil {
		if *req.Reaction == "" {
			add("reaction", sql.NullString{Valid: false})
		} else {
			add("reaction", sql.NullString{String: *req.Reaction, Valid: true})
		}
	}
	if req.DetectedDate != nil {
		if *req.DetectedDate == "" {
			add("detected_date", sql.NullTime{Valid: false})
		} else {
			t, err := time.Parse("2006-01-02", *req.DetectedDate)
			if err != nil {
				return err
			}
			add("detected_date", sql.NullTime{Time: t, Valid: true})
		}
	}
	if req.Severity != nil {
		add("severity", *req.Severity)
	}
	if req.Note != nil {
		if *req.Note == "" {
			add("note", sql.NullString{Valid: false})
		} else {
			add("note", sql.NullString{String: *req.Note, Valid: true})
		}
	}

	if len(setParts) == 0 {
		return nil
	}

	query := fmt.Sprintf(`UPDATE allergy SET %s WHERE id = $%d`, strings.Join(setParts, ", "), argID)
	args = append(args, id)
	_, err := DB.Exec(query, args...)
	return err
}

func SoftDeleteAllergy(id uuid.UUID) error {
	return softDeleteByID(DB, "allergy", id)
}

func CheckAllergyFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("allergy", id, userID)
}

// ---------------------------------------------------------------------------
// Medication
// ---------------------------------------------------------------------------

func InsertMedication(petID uuid.UUID, userID string, req models.CreateMedicationRequest, idempotencyKey string) (uuid.UUID, error) {
	return insertMedicationWith(DB, petID, userID, req, idempotencyKey)
}

// InsertMedicationWith — InsertMedication на произвольном dbExecutor
// (внутри транзакции создания лекарства с набором напоминаний).
func InsertMedicationWith(exec dbExecutor, petID uuid.UUID, userID string, req models.CreateMedicationRequest, idempotencyKey string) (uuid.UUID, error) {
	return insertMedicationWith(exec, petID, userID, req, idempotencyKey)
}

func insertMedicationWith(exec dbExecutor, petID uuid.UUID, userID string, req models.CreateMedicationRequest, idempotencyKey string) (uuid.UUID, error) {
	weekdaysNS, err := medicationWeekdaysToNullString(req.Weekdays)
	if err != nil {
		return uuid.Nil, err
	}
	timesNS, err := medicationTimesToNullString(req.Times)
	if err != nil {
		return uuid.Nil, err
	}
	var intervalDays sql.NullInt64
	if req.IntervalDays != nil {
		intervalDays = sql.NullInt64{Int64: int64(*req.IntervalDays), Valid: true}
	}
	var startDate sql.NullTime
	if req.StartDate != nil {
		t, err := time.Parse("2006-01-02", *req.StartDate)
		if err != nil {
			return uuid.Nil, err
		}
		startDate = sql.NullTime{Time: t, Valid: true}
	}
	var endDate sql.NullTime
	if req.EndDate != nil {
		t, err := time.Parse("2006-01-02", *req.EndDate)
		if err != nil {
			return uuid.Nil, err
		}
		endDate = sql.NullTime{Time: t, Valid: true}
	}
	var note sql.NullString
	if req.Note != nil {
		note = sql.NullString{String: *req.Note, Valid: true}
	}

	var newID uuid.UUID
	err = exec.QueryRow(`
		INSERT INTO medication (pet_id, name, dosage, frequency_type, weekdays, interval_days, times, start_date, end_date, note, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id
	`, petID, req.Name, req.Dosage, req.FrequencyType, weekdaysNS, intervalDays, timesNS, startDate, endDate, note, idempotencyKeyToNullString(idempotencyKey), userID).Scan(&newID)
	if err != nil {
		log.Println("InsertMedication error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

// medicationSelectColumns — общий список колонок для GetMedicationsByPetID /
// GetMedicationByIDForUpdate, порядок должен совпадать с scanMedicationRow.
const medicationSelectColumns = `id, pet_id, name, dosage, frequency_type, weekdays, interval_days, times, start_date, end_date, reminder_plan_id, note, deleted_at, created_at`

// scanMedicationRow сканирует одну строку medication (обёртка над
// *sql.Row.Scan/*sql.Rows.Scan — обе сигнатуры совпадают) и разбирает
// jsonb-колонки weekdays/times в модельные срезы.
func scanMedicationRow(scan func(dest ...any) error) (models.MedicationDB, error) {
	var m models.MedicationDB
	var weekdaysNS, timesNS sql.NullString
	err := scan(&m.ID, &m.PetID, &m.Name, &m.Dosage, &m.FrequencyType, &weekdaysNS, &m.IntervalDays, &timesNS, &m.StartDate, &m.EndDate, &m.ReminderPlanID, &m.Note, &m.DeletedAt, &m.CreatedAt)
	if err != nil {
		return m, err
	}
	if m.Weekdays, err = medicationNullStringToWeekdays(weekdaysNS); err != nil {
		return m, err
	}
	if m.Times, err = medicationNullStringToTimes(timesNS); err != nil {
		return m, err
	}
	return m, nil
}

// GetMedicationsByPetID возвращает все неудалённые курсы лекарств питомца
// без сортировки/пагинации на уровне SQL — сортировка по next_dose требует
// вычисления в Go (см. handlers.GetPetMedicationsHandler), пагинация
// применяется уже к отсортированному списку.
func GetMedicationsByPetID(petID uuid.UUID) ([]models.MedicationDB, error) {
	rows, err := DB.Query(`
		SELECT `+medicationSelectColumns+`
		FROM medication
		WHERE pet_id = $1 AND deleted_at IS NULL
	`, petID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.MedicationDB
	for rows.Next() {
		m, err := scanMedicationRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

func GetMedicationByIDForUpdate(id uuid.UUID) (*models.MedicationDB, error) {
	return GetMedicationByIDWith(DB, id, false)
}

// GetMedicationByIDWith — GetMedicationByIDForUpdate на произвольном
// dbExecutor; lock=true блокирует строку до конца транзакции.
func GetMedicationByIDWith(exec dbExecutor, id uuid.UUID, lock bool) (*models.MedicationDB, error) {
	query := `
		SELECT ` + medicationSelectColumns + `
		FROM medication
		WHERE id = $1 AND deleted_at IS NULL`
	if lock {
		query += ` FOR UPDATE`
	}
	row := exec.QueryRow(query, id)
	m, err := scanMedicationRow(row.Scan)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// medicationWeekdaysToNullString/medicationTimesToNullString сериализуют
// nullable jsonb-поля medication.weekdays/medication.times: nil-срез -> SQL
// NULL (а не JSON "null"), непустой/пустой срез -> jsonb-массив.
func medicationWeekdaysToNullString(weekdays []int) (sql.NullString, error) {
	if weekdays == nil {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(weekdays)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(b), Valid: true}, nil
}

func medicationTimesToNullString(times []models.MedicationTimeSlot) (sql.NullString, error) {
	if times == nil {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(times)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(b), Valid: true}, nil
}

func medicationNullStringToWeekdays(ns sql.NullString) ([]int, error) {
	if !ns.Valid {
		return nil, nil
	}
	var out []int
	if err := json.Unmarshal([]byte(ns.String), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func medicationNullStringToTimes(ns sql.NullString) ([]models.MedicationTimeSlot, error) {
	if !ns.Valid {
		return nil, nil
	}
	var out []models.MedicationTimeSlot
	if err := json.Unmarshal([]byte(ns.String), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func derefMedicationIntSlice(p *[]int) []int {
	if p == nil {
		return nil
	}
	return *p
}

func derefMedicationTimesSlice(p *[]models.MedicationTimeSlot) []models.MedicationTimeSlot {
	if p == nil {
		return nil
	}
	return *p
}

// UpdateMedicationWith обновляет только явно переданные поля (см.
// models.OptionalField — поля расписания различают "не менять" и "явно
// обнулить"). reminder_plan_id этой функцией никогда не трогается —
// доступно только через SetMedicationReminderPlanIDWith.
func UpdateMedicationWith(exec dbExecutor, id uuid.UUID, req models.UpdateMedicationRequest) error {
	setParts := []string{}
	args := []any{}
	argID := 1
	add := func(field string, value any) {
		setParts = append(setParts, field+" = $"+strconv.Itoa(argID))
		args = append(args, value)
		argID++
	}

	if req.Name != nil {
		add("name", *req.Name)
	}
	if req.Dosage != nil {
		add("dosage", *req.Dosage)
	}
	if req.FrequencyType != nil {
		add("frequency_type", *req.FrequencyType)
	}
	if req.Weekdays.Set {
		ns, err := medicationWeekdaysToNullString(derefMedicationIntSlice(req.Weekdays.Value))
		if err != nil {
			return err
		}
		add("weekdays", ns)
	}
	if req.IntervalDays.Set {
		if req.IntervalDays.Value == nil {
			add("interval_days", sql.NullInt64{})
		} else {
			add("interval_days", sql.NullInt64{Int64: int64(*req.IntervalDays.Value), Valid: true})
		}
	}
	if req.Times.Set {
		ns, err := medicationTimesToNullString(derefMedicationTimesSlice(req.Times.Value))
		if err != nil {
			return err
		}
		add("times", ns)
	}
	if req.StartDate.Set {
		if req.StartDate.Value == nil {
			add("start_date", sql.NullTime{})
		} else {
			t, err := time.Parse("2006-01-02", *req.StartDate.Value)
			if err != nil {
				return err
			}
			add("start_date", sql.NullTime{Time: t, Valid: true})
		}
	}
	if req.EndDate.Set {
		if req.EndDate.Value == nil {
			add("end_date", sql.NullTime{})
		} else {
			t, err := time.Parse("2006-01-02", *req.EndDate.Value)
			if err != nil {
				return err
			}
			add("end_date", sql.NullTime{Time: t, Valid: true})
		}
	}
	if req.Note != nil {
		if *req.Note == "" {
			add("note", sql.NullString{Valid: false})
		} else {
			add("note", sql.NullString{String: *req.Note, Valid: true})
		}
	}

	if len(setParts) == 0 {
		return nil
	}

	query := fmt.Sprintf(`UPDATE medication SET %s WHERE id = $%d`, strings.Join(setParts, ", "), argID)
	args = append(args, id)
	_, err := exec.Exec(query, args...)
	return err
}

func SoftDeleteMedication(id uuid.UUID) error {
	return softDeleteByID(DB, "medication", id)
}

// SoftDeleteMedicationWith — SoftDeleteMedication на произвольном
// dbExecutor.
func SoftDeleteMedicationWith(exec dbExecutor, id uuid.UUID) error {
	return softDeleteByID(exec, "medication", id)
}

func CheckMedicationFileOwnership(id uuid.UUID, userID string) (AccessCheck, error) {
	return checkChildFileOwnership("medication", id, userID)
}

// SetMedicationReminderPlanIDWith записывает ссылку лекарства на настройки
// напоминания набора приёмов (Valid=false — набора нет).
func SetMedicationReminderPlanIDWith(exec dbExecutor, id uuid.UUID, planID uuid.NullUUID) error {
	_, err := exec.Exec(`UPDATE medication SET reminder_plan_id = $1 WHERE id = $2`, planID, id)
	return err
}

// ---------------------------------------------------------------------------
// Общие для всех 5 сущностей ветпаспорта хелперы.
// ---------------------------------------------------------------------------

// softDeleteByID — общая реализация мягкого удаления по id для таблиц
// ветпаспорта (vaccination/disease/vet_visit/allergy/medication): их схема
// одинакова в части id/deleted_at, поэтому таблица параметризована именем, а
// не дублированием пяти идентичных функций. table — константа, задаётся
// только вызовами внутри этого файла, поэтому конкатенация имени в SQL не
// является инъекцией пользовательских данных.
func softDeleteByID(exec dbExecutor, table string, id uuid.UUID) error {
	query := fmt.Sprintf(`UPDATE %s SET deleted_at = $1 WHERE id = $2 AND deleted_at IS NULL`, table)
	now := time.Now().UTC()
	result, err := exec.Exec(query, now, id)
	if err != nil {
		log.Printf("softDeleteByID(%s) error: %v", table, err)
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// checkChildFileOwnership — общая реализация Check<Entity>FileOwnership для
// таблиц ветпаспорта: запись не удалена, её питомец не удалён и доступен
// userID (владение или выданный доступ); операции с файлами — записи, поэтому
// нужна роль owner или full, иначе AccessReadOnly. table — константа,
// задаётся только вызовами внутри этого файла.
func checkChildFileOwnership(table string, id uuid.UUID, userID string) (AccessCheck, error) {
	query := fmt.Sprintf(`
		SELECT CASE WHEN pet.user_id = $2 THEN 'owner' ELSE pa.role END
		FROM %s t
		JOIN pet ON pet.id = t.pet_id AND pet.deleted_at IS NULL
		LEFT JOIN pet_access pa ON pa.pet_id = pet.id AND pa.user_id = $2
		WHERE t.id = $1 AND t.deleted_at IS NULL AND (pet.user_id = $2 OR pa.user_id IS NOT NULL)
	`, table)
	var role string
	err := DB.QueryRow(query, id, userID).Scan(&role)
	if err == sql.ErrNoRows {
		return AccessNone, nil
	}
	if err != nil {
		return AccessNone, err
	}
	return accessCheckFromRole(role), nil
}

// nullableText превращает необязательную строку в sql.NullString: nil и
// пустая строка — NULL.
func nullableText(s *string) sql.NullString {
	if s == nil || *s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

// nullableDate разбирает необязательную дату YYYY-MM-DD: nil и пустая строка —
// NULL.
func nullableDate(s *string) (sql.NullTime, error) {
	if s == nil || *s == "" {
		return sql.NullTime{}, nil
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return sql.NullTime{}, err
	}
	return sql.NullTime{Time: t, Valid: true}, nil
}

// VaccinationTimeOfDay приводит время суток к виду 'HH:MM' (секунды
// отбрасываются); пустое значение — время не указано (NULL).
func VaccinationTimeOfDay(s *string) sql.NullString {
	if s == nil || len(*s) < 5 {
		return sql.NullString{}
	}
	return sql.NullString{String: (*s)[:5], Valid: true}
}

// VaccinationInsertFromRequest строит поля вставки прививки из тела запроса
// создания (даты разбираются из YYYY-MM-DD): общая часть создания через API и
// переноса локальных данных. Ссылки на связанные записи, завершение,
// предыдущую прививку и ключ идемпотентности вызывающий задаёт сам.
func VaccinationInsertFromRequest(petID uuid.UUID, userID string, req models.CreateVaccinationRequest) (VaccinationInsert, error) {
	administeredDate, err := time.Parse("2006-01-02", req.AdministeredDate)
	if err != nil {
		return VaccinationInsert{}, err
	}
	nextDate, err := nullableDate(req.NextDate)
	if err != nil {
		return VaccinationInsert{}, err
	}
	batchExpiresOn, err := nullableDate(req.BatchExpiresOn)
	if err != nil {
		return VaccinationInsert{}, err
	}
	return VaccinationInsert{
		PetID:            petID,
		UserID:           userID,
		Name:             req.Name,
		AdministeredDate: administeredDate,
		AdministeredTime: VaccinationTimeOfDay(req.AdministeredTime),
		NextDate:         nextDate,
		Manufacturer:     nullableText(req.Manufacturer),
		BatchNumber:      nullableText(req.BatchNumber),
		BatchExpiresOn:   batchExpiresOn,
		Clinic:           nullableText(req.Clinic),
		Veterinarian:     nullableText(req.Veterinarian),
	}, nil
}

// GetVetPassportEntityIDByIdempotencyKeyOrNil — то же, что
// GetVetPassportEntityIDByIdempotencyKey, но отсутствие записи не ошибка:
// возвращает uuid.Nil.
func GetVetPassportEntityIDByIdempotencyKeyOrNil(table VetPassportTable, petID uuid.UUID, idempotencyKey string) (uuid.UUID, error) {
	id, err := GetVetPassportEntityIDByIdempotencyKey(table, petID, idempotencyKey)
	if err == sql.ErrNoRows {
		return uuid.Nil, nil
	}
	return id, err
}
