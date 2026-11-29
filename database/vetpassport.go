// Ветпаспорт (медкарта питомца): общий SQL-слой его сущностей, вакцинации и
// аллергии; болезни, визиты и лекарства — в disease.go, vet_visit.go и
// medication.go. Записи удаляются мягко (deleted_at); ownership-проверка для
// generic-механизма файлов сущностей (см. handlers/files.go) — через
// Check<Entity>FileOwnership.
package database

import (
	"database/sql"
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

// VaccinationInsert — поля вставляемой строки vaccination. ReminderPlanID при
// создании обычно пуст: id прививки нужен настройкам как source_id, поэтому
// ссылка записывается отдельно (SetVaccinationReminderPlanWith); при переносе
// локальных данных настройки уже существуют и ссылка задаётся сразу.
type VaccinationInsert struct {
	PetID               uuid.UUID
	UserID              string
	Name                string
	ScheduledDate       sql.NullTime
	AdministeredDate    sql.NullTime
	AdministeredTime    sql.NullString
	PreviousID          uuid.NullUUID
	Manufacturer        sql.NullString
	BatchNumber         sql.NullString
	BatchExpiresOn      sql.NullTime
	Clinic              sql.NullString
	Veterinarian        sql.NullString
	BatchID             uuid.NullUUID
	ReminderSnapshot    []byte
	AdministeredEventID uuid.NullUUID
	ReminderPlanID      uuid.NullUUID
	IdempotencyKey      string
}

// DiseaseInsertFromRequest строит поля вставки заболевания из проверенного
// тела запроса создания: общая часть создания через API и переноса локальных
// данных.
func DiseaseInsertFromRequest(petID uuid.UUID, userID string, req models.CreateDiseaseRequest) (DiseaseInsert, error) {
	diagnosedDate, err := time.Parse("2006-01-02", req.DiagnosedDate)
	if err != nil {
		return DiseaseInsert{}, err
	}
	resolvedDate, err := nullableDate(req.ResolvedDate)
	if err != nil {
		return DiseaseInsert{}, err
	}
	return DiseaseInsert{
		PetID:         petID,
		UserID:        userID,
		Name:          req.Name,
		DiagnosedDate: diagnosedDate,
		Status:        req.Status,
		IsChronic:     req.IsChronic != nil && *req.IsChronic,
		ResolvedDate:  resolvedDate,
		Note:          nullableText(req.Note),
	}, nil
}

// VetVisitInsertFromRequest — то же для визита; состояние, факт и ссылки
// вызывающий задаёт сам.
func VetVisitInsertFromRequest(petID uuid.UUID, userID string, req models.CreateVetVisitRequest) (VetVisitInsert, error) {
	visitDate, err := time.Parse("2006-01-02", req.VisitDate)
	if err != nil {
		return VetVisitInsert{}, err
	}
	var cost sql.NullFloat64
	if req.Cost != nil {
		cost = sql.NullFloat64{Float64: *req.Cost, Valid: true}
	}
	return VetVisitInsert{
		PetID:     petID,
		UserID:    userID,
		VisitDate: visitDate,
		VisitTime: TimeOfDayHHMM(req.VisitTime),
		Reason:    req.Reason,
		Clinic:    nullableText(req.Clinic),
		Cost:      cost,
		Note:      nullableText(req.Note),
	}, nil
}

// InsertVaccinationWith вставляет прививку на произвольном dbExecutor
// (обычно — внутри транзакции создания, где вместе с ней создаются факт или
// настройки напоминаний, либо внутри транзакции переноса локальных данных, см.
// ImportLocalData).
func InsertVaccinationWith(exec dbExecutor, v VaccinationInsert) (uuid.UUID, error) {
	var snapshot any
	if len(v.ReminderSnapshot) > 0 {
		snapshot = string(v.ReminderSnapshot)
	}
	var newID uuid.UUID
	err := exec.QueryRow(`
		INSERT INTO vaccination (pet_id, name, scheduled_date, administered_date, administered_time,
		                         previous_vaccination_id, manufacturer, batch_number, batch_expires_on, clinic, veterinarian,
		                         batch_id, reminder_snapshot, administered_event_id, reminder_plan_id, idempotency_key, user_id)
		VALUES ($1, $2, $3, $4, $5::time, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15, $16, $17)
		RETURNING id
	`, v.PetID, v.Name, v.ScheduledDate, v.AdministeredDate, v.AdministeredTime,
		v.PreviousID, v.Manufacturer, v.BatchNumber, v.BatchExpiresOn, v.Clinic, v.Veterinarian,
		v.BatchID, snapshot, v.AdministeredEventID, v.ReminderPlanID, idempotencyKeyToNullString(v.IdempotencyKey), v.UserID).Scan(&newID)
	if err != nil {
		log.Println("InsertVaccination error:", err)
		return uuid.Nil, err
	}
	return newID, nil
}

// vaccinationColumns — столбцы прививки в порядке scanVaccination (строка
// vaccination имеет алиас v): время суток отдаётся строкой 'HH24:MI';
// previous_vaccination_id не отдаётся, если предыдущая мягко удалена;
// has_successor — есть неудалённая следующая; время и повтор напоминания на
// плановую дату берутся из его настроек.
const vaccinationColumns = `v.id, v.pet_id, v.name, v.scheduled_date, v.administered_date, to_char(v.administered_time, 'HH24:MI'),
	(SELECT prev.id FROM vaccination prev WHERE prev.id = v.previous_vaccination_id AND prev.deleted_at IS NULL),
	EXISTS (SELECT 1 FROM vaccination succ WHERE succ.previous_vaccination_id = v.id AND succ.deleted_at IS NULL),
	v.manufacturer, v.batch_number, v.batch_expires_on, v.clinic, v.veterinarian,
	v.batch_id, v.reminder_snapshot, v.administered_event_id, v.reminder_plan_id,
	(SELECT left(np.times[1], 5) FROM reminder_plan np WHERE np.id = v.reminder_plan_id),
	(SELECT np.repeat_interval_days FROM reminder_plan np WHERE np.id = v.reminder_plan_id),
	v.deleted_at`

func scanVaccination(scan func(dest ...any) error) (models.VaccinationDB, error) {
	var v models.VaccinationDB
	err := scan(&v.ID, &v.PetID, &v.Name, &v.ScheduledDate, &v.AdministeredDate, &v.AdministeredTime,
		&v.PreviousVaccinationID, &v.HasSuccessor,
		&v.Manufacturer, &v.BatchNumber, &v.BatchExpiresOn, &v.Clinic, &v.Veterinarian,
		&v.BatchID, &v.ReminderSnapshot, &v.AdministeredEventID, &v.ReminderPlanID, &v.ReminderTime, &v.ReminderRepeatDays, &v.DeletedAt)
	return v, err
}

// GetVaccinationsByPetID возвращает неудалённые прививки питомца: сначала
// запланированные по scheduled_date, затем сделанные по убыванию
// administered_date.
func GetVaccinationsByPetID(petID uuid.UUID, limit, offset int) ([]models.VaccinationDB, error) {
	rows, err := DB.Query(`
		SELECT `+vaccinationColumns+`
		FROM vaccination v
		WHERE v.pet_id = $1 AND v.deleted_at IS NULL
		ORDER BY (v.administered_date IS NOT NULL), CASE WHEN v.administered_date IS NULL THEN v.scheduled_date END,
		         v.administered_date DESC, v.created_at DESC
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

// VaccinationUpdate — изменения строки vaccination; nil-поле не меняется. Для
// nullable-полей значение с Valid=false очищает столбец.
type VaccinationUpdate struct {
	Name             *string
	ScheduledDate    *time.Time
	AdministeredDate *sql.NullTime
	// AdministeredTime — итоговое administered_time ('HH:MM' либо NULL).
	AdministeredTime *sql.NullString
	PreviousID       *uuid.NullUUID
	Manufacturer     *sql.NullString
	BatchNumber      *sql.NullString
	BatchExpiresOn   *sql.NullTime
	Clinic           *sql.NullString
	Veterinarian     *sql.NullString
	// ReminderSnapshot — JSON либо пустая строка (очистить).
	ReminderSnapshot *string
	CompletionKey    *string
	// AdministeredEventID/ReminderPlanID — non-nil только когда изменение
	// создало, заменило либо убрало связанную запись (Valid=false — очистить
	// ссылку).
	AdministeredEventID *uuid.NullUUID
	ReminderPlanID      *uuid.NullUUID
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
	if upd.ScheduledDate != nil {
		add("scheduled_date", *upd.ScheduledDate)
	}
	if upd.AdministeredDate != nil {
		add("administered_date", *upd.AdministeredDate)
	}
	if upd.AdministeredTime != nil {
		add("administered_time", *upd.AdministeredTime)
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
	if upd.ReminderSnapshot != nil {
		add("reminder_snapshot", idempotencyKeyToNullString(*upd.ReminderSnapshot))
	}
	if upd.CompletionKey != nil {
		add("completion_key", idempotencyKeyToNullString(*upd.CompletionKey))
	}
	if upd.AdministeredEventID != nil {
		add("administered_event_id", *upd.AdministeredEventID)
	}
	if upd.ReminderPlanID != nil {
		add("reminder_plan_id", *upd.ReminderPlanID)
	}

	if len(setParts) == 0 {
		return nil
	}

	args = append(args, id)
	query := fmt.Sprintf(`UPDATE vaccination SET %s WHERE id = $%d`, strings.Join(setParts, ", "), len(args))
	_, err := exec.Exec(query, args...)
	return err
}

// GetVaccinationSuccessorIDWith возвращает id неудалённой следующей прививки
// либо uuid.Nil.
func GetVaccinationSuccessorIDWith(exec dbExecutor, previousID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := exec.QueryRow(`
		SELECT id FROM vaccination WHERE previous_vaccination_id = $1 AND deleted_at IS NULL
	`, previousID).Scan(&id)
	if err == sql.ErrNoRows {
		return uuid.Nil, nil
	}
	return id, err
}

// GetVaccinationIDByCreateKey возвращает id записи питомца, созданной либо
// отмеченной запросом с этим Idempotency-Key, либо uuid.Nil.
func GetVaccinationIDByCreateKey(petID uuid.UUID, key string) (uuid.UUID, error) {
	var id uuid.UUID
	err := DB.QueryRow(`
		SELECT id FROM vaccination WHERE pet_id = $1 AND (idempotency_key = $2 OR completion_key = $2) LIMIT 1
	`, petID, key).Scan(&id)
	if err == sql.ErrNoRows {
		return uuid.Nil, nil
	}
	return id, err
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

// TimeOfDayHHMM приводит время суток к виду 'HH:MM' (секунды
// отбрасываются); пустое значение — время не указано (NULL).
func TimeOfDayHHMM(s *string) sql.NullString {
	if s == nil || len(*s) < 5 {
		return sql.NullString{}
	}
	return sql.NullString{String: (*s)[:5], Valid: true}
}

// VaccinationInsertFromRequest строит поля вставки прививки из тела запроса
// создания (даты разбираются из YYYY-MM-DD): общая часть создания через API и
// переноса локальных данных. Ссылки на связанные записи, предыдущую прививку и
// ключ идемпотентности вызывающий задаёт сам.
func VaccinationInsertFromRequest(petID uuid.UUID, userID string, req models.CreateVaccinationRequest) (VaccinationInsert, error) {
	scheduledDate, err := nullableDate(req.ScheduledDate)
	if err != nil {
		return VaccinationInsert{}, err
	}
	administeredDate, err := nullableDate(req.AdministeredDate)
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
		ScheduledDate:    scheduledDate,
		AdministeredDate: administeredDate,
		AdministeredTime: TimeOfDayHHMM(req.AdministeredTime),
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
