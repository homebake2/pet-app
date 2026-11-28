// Package models: типы фичи «Ведпаспорт» (медкарта питомца) — 5 pet_id-scoped
// сущностей (Vaccination, Disease, VetVisit, Allergy, Medication), каждая с
// soft-delete (deleted_at) и до 10 файлов через generic-механизм файлов
// сущностей (см. handlers/files.go). Контракт — components.schemas
// GetVaccination*/GetDisease*/GetVetVisit*/GetAllergy*/GetMedication* в
// open-api/spec.json.
package models

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Лимиты длины текстовых полей — см. соответствующие схемы spec.json.
const (
	VaccinationNameMaxLen = 100
	// VaccinationExtraRemindersMax — максимум дополнительных напоминаний
	// одной прививки.
	VaccinationExtraRemindersMax = 5
	AllergyAllergenMaxLen        = 100
	AllergyReactionMaxLen        = 200
	AllergyNoteMaxLen            = 1000
)

var allowedAllergySeverities = map[string]bool{
	"mild":     true,
	"moderate": true,
	"severe":   true,
}

// IsValidAllergySeverity проверяет значение AllergySeverityEnum.
func IsValidAllergySeverity(v string) bool {
	return allowedAllergySeverities[v]
}

// ---------------------------------------------------------------------------
// Vaccination
// ---------------------------------------------------------------------------

type VaccinationDB struct {
	ID               uuid.UUID
	PetID            uuid.UUID
	Name             string
	AdministeredDate time.Time
	// AdministeredTime — время суток введения, 'HH:MM' (местное время пояса
	// запроса, не зависит от правок факта в календаре); не задано, если время
	// введения не указано (факт в календаре без времени).
	AdministeredTime sql.NullString
	NextDate         sql.NullTime
	// CompletedAt — момент завершения (отметка «выполнено», отметка в
	// Ветпаспорте либо связывание с новой вакцинацией); при заданном
	// CompletedAt NextDate пуст. CompletedOn — календарная дата фактического
	// выполнения, задана вместе с CompletedAt.
	CompletedAt sql.NullTime
	CompletedOn sql.NullTime
	// PreviousVaccinationID — предыдущая вакцинация цепочки; на чтении не
	// задан, если предыдущая мягко удалена.
	PreviousVaccinationID uuid.NullUUID
	// HasSuccessor — существует неудалённая вакцинация-продолжение.
	HasSuccessor        bool
	Manufacturer        sql.NullString
	BatchNumber         sql.NullString
	BatchExpiresOn      sql.NullTime
	Clinic              sql.NullString
	Veterinarian        sql.NullString
	AdministeredEventID uuid.NullUUID
	// NextPlanID — настройки напоминания на дату следующей вакцинации;
	// NULL, если напоминания нет либо его настроек уже нет.
	NextPlanID uuid.NullUUID
	// NextReminderTime ('HH:MM') и NextReminderRepeatDays — время суток и
	// повтор напоминания на следующую дату (из его настроек); не заданы без
	// NextPlanID.
	NextReminderTime       sql.NullString
	NextReminderRepeatDays sql.NullInt64
	DeletedAt              sql.NullTime
}

// Значения VaccinationReminderRepeatEnum.
const (
	VaccinationRepeatNone      = "none"
	VaccinationRepeatDaily     = "daily"
	VaccinationRepeatEvery2    = "every_2_days"
	VaccinationRepeatEvery3    = "every_3_days"
	VaccinationDetailMaxLen    = 100
	VaccinationBatchNumberMax  = 50
	VaccinationBulkMaxPets     = 10
	VaccinationDefaultReminder = "09:00"
)

// VaccinationRepeatDays переводит значение VaccinationReminderRepeatEnum в
// repeat_interval_days настроек (none — NULL); ok=false для неизвестного
// значения.
func VaccinationRepeatDays(repeat string) (days sql.NullInt64, ok bool) {
	switch repeat {
	case "", VaccinationRepeatNone:
		return sql.NullInt64{}, true
	case VaccinationRepeatDaily:
		return sql.NullInt64{Int64: 1, Valid: true}, true
	case VaccinationRepeatEvery2:
		return sql.NullInt64{Int64: 2, Valid: true}, true
	case VaccinationRepeatEvery3:
		return sql.NullInt64{Int64: 3, Valid: true}, true
	default:
		return sql.NullInt64{}, false
	}
}

// VaccinationRepeatFromDays — обратное преобразование repeat_interval_days
// в значение VaccinationReminderRepeatEnum.
func VaccinationRepeatFromDays(days sql.NullInt64) string {
	if !days.Valid {
		return VaccinationRepeatNone
	}
	switch days.Int64 {
	case 1:
		return VaccinationRepeatDaily
	case 2:
		return VaccinationRepeatEvery2
	case 3:
		return VaccinationRepeatEvery3
	default:
		return VaccinationRepeatNone
	}
}

// VaccinationExtraReminderRequest — элемент extra_reminders запросов
// создания и редактирования прививки: момент дополнительного напоминания
// (местное время часового пояса tz). PlanID задаётся только при
// редактировании существующего дополнительного напоминания.
type VaccinationExtraReminderRequest struct {
	PlanID *string `json:"plan_id,omitempty"`
	Date   string  `json:"date"`
	Time   string  `json:"time"`
}

// VaccinationExtraReminderResponse — дополнительное напоминание прививки в
// ответе GET: id настроек и момент в часовом поясе настроек.
type VaccinationExtraReminderResponse struct {
	PlanID string `json:"plan_id"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

// CreateVaccinationRequest — тело запроса POST /pet/{id}/vaccinations.
type CreateVaccinationRequest struct {
	Name              string  `json:"name"`
	AdministeredDate  string  `json:"administered_date"`
	NextDate          *string `json:"next_date,omitempty"`
	AddReminderOnNext *bool   `json:"add_reminder_on_next,omitempty"`
	// AdministeredTime — время суток введения: хранится в прививке и задаёт
	// время факта на дату введения; без него время не указано (факт без
	// времени). NextReminderTime — время суток напоминания на next_date (по
	// умолчанию 09:00); NextReminderRepeat — повтор этого напоминания.
	AdministeredTime   *string `json:"administered_time,omitempty"`
	NextReminderTime   *string `json:"next_reminder_time,omitempty"`
	NextReminderRepeat *string `json:"next_reminder_repeat,omitempty"`
	// ExtraReminders — дополнительные напоминания (до 5), допустимы только
	// при заданной next_date.
	ExtraReminders []VaccinationExtraReminderRequest `json:"extra_reminders,omitempty"`
	// SkipAdministeredEvent — не создавать факт на дату введения.
	SkipAdministeredEvent bool `json:"skip_administered_event,omitempty"`
	// PreviousVaccinationID — связанная (предыдущая) вакцинация.
	PreviousVaccinationID *string `json:"previous_vaccination_id,omitempty"`
	// Сведения о вакцине и о том, кто её вводил.
	Manufacturer   *string `json:"manufacturer,omitempty"`
	BatchNumber    *string `json:"batch_number,omitempty"`
	BatchExpiresOn *string `json:"batch_expires_on,omitempty"`
	Clinic         *string `json:"clinic,omitempty"`
	Veterinarian   *string `json:"veterinarian,omitempty"`
}

// CreateVaccinationBulkRequest — тело запроса POST /vaccinations/bulk: поля
// создания вакцинации и pet_ids вместо питомца из пути. Поля
// skip_administered_event и previous_vaccination_id в массовом создании не
// допускаются (проверяется по сырому телу).
type CreateVaccinationBulkRequest struct {
	PetIDs []string `json:"pet_ids"`
	CreateVaccinationRequest
}

// VaccinationBulkItemResponse — элемент ответа массового создания.
type VaccinationBulkItemResponse struct {
	PetID string `json:"pet_id"`
	ID    string `json:"id"`
	VaccinationLinkIDs
}

// VaccinationBulkResponse — тело ответа 201 POST /vaccinations/bulk.
type VaccinationBulkResponse struct {
	Items []VaccinationBulkItemResponse `json:"items"`
}

// CompleteVaccinationRequest — тело запроса POST /vaccinations/{id}/complete.
type CompleteVaccinationRequest struct {
	PerformedDate string  `json:"performed_date"`
	PerformedTime *string `json:"performed_time,omitempty"`
}

// CompleteVaccinationResponse — тело ответа POST /vaccinations/{id}/complete.
type CompleteVaccinationResponse struct {
	FactEventID string `json:"fact_event_id"`
}

// UpdateVaccinationRequest — тело запроса PATCH /vaccinations/{id}. Nullable
// поля (next_date, administered_time, previous_vaccination_id, поля
// сведений) очищаются передачей пустой строки "" — тем же соглашением, что и
// UpdateEventRequest.Notes; явный JSON null хендлер приводит к "".
type UpdateVaccinationRequest struct {
	Name               *string `json:"name,omitempty"`
	AdministeredDate   *string `json:"administered_date,omitempty"`
	NextDate           *string `json:"next_date,omitempty"`
	AddReminderOnNext  *bool   `json:"add_reminder_on_next,omitempty"`
	AdministeredTime   *string `json:"administered_time,omitempty"`
	NextReminderTime   *string `json:"next_reminder_time,omitempty"`
	NextReminderRepeat *string `json:"next_reminder_repeat,omitempty"`
	// ExtraReminders — полный итоговый набор дополнительных напоминаний; nil
	// (поле не передано) — не менять. Пустой срез — передан [].
	ExtraReminders *[]VaccinationExtraReminderRequest `json:"extra_reminders,omitempty"`
	// ShiftExtraReminders — при смене next_date сдвинуть дополнительные
	// напоминания на столько же дней («Отложить»).
	ShiftExtraReminders   *bool   `json:"shift_extra_reminders,omitempty"`
	PreviousVaccinationID *string `json:"previous_vaccination_id,omitempty"`
	Manufacturer          *string `json:"manufacturer,omitempty"`
	BatchNumber           *string `json:"batch_number,omitempty"`
	BatchExpiresOn        *string `json:"batch_expires_on,omitempty"`
	Clinic                *string `json:"clinic,omitempty"`
	Veterinarian          *string `json:"veterinarian,omitempty"`
}

type VaccinationResponse struct {
	ID               string  `json:"id"`
	PetID            string  `json:"pet_id"`
	Name             string  `json:"name"`
	AdministeredDate string  `json:"administered_date"`
	AdministeredTime *string `json:"administered_time,omitempty"`
	NextDate         *string `json:"next_date,omitempty"`
	// NextReminderTime и NextReminderRepeat — время и повтор напоминания на
	// следующую дату; повтор none, если напоминания нет.
	NextReminderTime      *string                            `json:"next_reminder_time,omitempty"`
	NextReminderRepeat    string                             `json:"next_reminder_repeat"`
	CompletedAt           *string                            `json:"completed_at,omitempty"`
	CompletedOn           *string                            `json:"completed_on,omitempty"`
	PreviousVaccinationID *string                            `json:"previous_vaccination_id,omitempty"`
	HasSuccessor          bool                               `json:"has_successor"`
	Manufacturer          *string                            `json:"manufacturer,omitempty"`
	BatchNumber           *string                            `json:"batch_number,omitempty"`
	BatchExpiresOn        *string                            `json:"batch_expires_on,omitempty"`
	Clinic                *string                            `json:"clinic,omitempty"`
	Veterinarian          *string                            `json:"veterinarian,omitempty"`
	AdministeredEventID   *string                            `json:"administered_event_id,omitempty"`
	NextPlanID            *string                            `json:"next_plan_id,omitempty"`
	ExtraReminders        []VaccinationExtraReminderResponse `json:"extra_reminders"`
	FilesCount            int                                `json:"files_count"`
	// Author — пользователь, создавший запись; null, пока питомцем пользуется
	// один человек.
	Author *EventAuthor `json:"author"`
}

type VaccinationListResponse struct {
	Items []VaccinationResponse `json:"items"`
}

// ---------------------------------------------------------------------------
// Allergy
// ---------------------------------------------------------------------------

type AllergyDB struct {
	ID           uuid.UUID
	PetID        uuid.UUID
	Allergen     string
	Reaction     sql.NullString
	DetectedDate sql.NullTime
	Severity     string
	Note         sql.NullString
	DeletedAt    sql.NullTime
}

type CreateAllergyRequest struct {
	Allergen     string  `json:"allergen"`
	Reaction     *string `json:"reaction,omitempty"`
	DetectedDate *string `json:"detected_date,omitempty"`
	Severity     string  `json:"severity"`
	Note         *string `json:"note,omitempty"`
}

type UpdateAllergyRequest struct {
	Allergen     *string `json:"allergen,omitempty"`
	Reaction     *string `json:"reaction,omitempty"`
	DetectedDate *string `json:"detected_date,omitempty"`
	Severity     *string `json:"severity,omitempty"`
	Note         *string `json:"note,omitempty"`
}

type AllergyResponse struct {
	ID           string  `json:"id"`
	PetID        string  `json:"pet_id"`
	Allergen     string  `json:"allergen"`
	Reaction     *string `json:"reaction,omitempty"`
	DetectedDate *string `json:"detected_date,omitempty"`
	Severity     string  `json:"severity"`
	Note         *string `json:"note,omitempty"`
	FilesCount   int     `json:"files_count"`
	// Author — пользователь, создавший запись; null, пока питомцем пользуется
	// один человек.
	Author *EventAuthor `json:"author"`
}

type AllergyListResponse struct {
	Items []AllergyResponse `json:"items"`
}

// VaccinationLinkIDs — id связанных с прививкой записей: факт на дату
// введения и настройки напоминания на следующую дату (null — записи нет).
type VaccinationLinkIDs struct {
	AdministeredEventID *string `json:"administered_event_id"`
	NextPlanID          *string `json:"next_plan_id"`
}

// VaccinationCreatedResponse — тело ответа 201 Created для POST
// /pet/{id}/vaccinations: id прививки и id созданных ею записей. Повтор
// запроса с тем же Idempotency-Key возвращает только id (связанные записи
// клиент получит из списка прививок).
type VaccinationCreatedResponse struct {
	ID string `json:"id"`
	VaccinationLinkIDs
}

// IDResponse — тело ответа 201 Created для POST /pet/{id}/vaccinations|diseases|vet-visits|allergies|medications
// (GetVaccinationIdResponseRequest / GetDiseaseIdResponseRequest / ... — все
// одной формы: {id}).
type IDResponse struct {
	ID string `json:"id"`
}

// Детальные ответы GET /{entity}/{id}: та же запись, что в списке, плюс
// полный список прикреплённых файлов с presigned-ссылками (в списке — только
// files_count). Files — всегда не-nil срез.
type VaccinationDetailResponse struct {
	VaccinationResponse
	Files []EventFileItem `json:"files"`
}

type AllergyDetailResponse struct {
	AllergyResponse
	Files []EventFileItem `json:"files"`
}

// VetpassportFileItem — элемент GET /pet/{id}/vetpassport/files.
type VetpassportFileItem struct {
	FileID      string  `json:"file_id"`
	URL         string  `json:"url"`
	ContentType string  `json:"content_type"`
	Filename    *string `json:"filename"`
	RecordType  string  `json:"record_type"`
	RecordID    string  `json:"record_id"`
	RecordTitle string  `json:"record_title"`
	RecordDate  *string `json:"record_date"`
}

type VetpassportFilesResponse struct {
	Items []VetpassportFileItem `json:"items"`
}
