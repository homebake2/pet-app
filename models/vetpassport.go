// Package models: типы фичи «Ведпаспорт» (медкарта питомца) — 5 pet_id-scoped
// сущностей (Vaccination, Disease, VetVisit, Allergy, Medication), каждая с
// soft-delete (deleted_at) и до 10 файлов через generic-механизм файлов
// сущностей (см. handlers/files.go). Контракт — components.schemas
// GetVaccination*/GetDisease*/GetVetVisit*/GetAllergy*/GetMedication* в
// open-api/spec.json.
package models

import (
	"database/sql"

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

// VaccinationDB — одна прививка: запланированная (AdministeredDate не задана)
// либо сделанная.
type VaccinationDB struct {
	ID    uuid.UUID
	PetID uuid.UUID
	Name  string
	// ScheduledDate — плановая дата; задана у запланированной и сохраняется
	// после отметки «выполнено». Не задана у записи, созданной сразу сделанной.
	ScheduledDate    sql.NullTime
	AdministeredDate sql.NullTime
	// AdministeredTime — время суток введения, 'HH:MM' (местное время пояса
	// запроса); только у сделанной.
	AdministeredTime sql.NullString
	// PreviousVaccinationID — предыдущая прививка цепочки; на чтении не задан,
	// если предыдущая мягко удалена.
	PreviousVaccinationID uuid.NullUUID
	// HasSuccessor — существует неудалённая следующая прививка.
	HasSuccessor   bool
	Manufacturer   sql.NullString
	BatchNumber    sql.NullString
	BatchExpiresOn sql.NullTime
	Clinic         sql.NullString
	Veterinarian   sql.NullString
	// BatchID — общий признак запланированных прививок, созданных одним
	// действием для нескольких питомцев.
	BatchID uuid.NullUUID
	// ReminderSnapshot — напоминания на момент отметки «выполнено» (JSON
	// VaccinationReminderSnapshot), нужны для отмены отметки.
	ReminderSnapshot    []byte
	AdministeredEventID uuid.NullUUID
	// ReminderPlanID — настройки напоминания на плановую дату; NULL, если
	// напоминания нет либо его настроек уже нет.
	ReminderPlanID uuid.NullUUID
	// ReminderTime ('HH:MM') и ReminderRepeatDays — из настроек ReminderPlanID.
	ReminderTime       sql.NullString
	ReminderRepeatDays sql.NullInt64
	DeletedAt          sql.NullTime
}

// IsPlanned сообщает, что прививка ещё не сделана.
func (v VaccinationDB) IsPlanned() bool {
	return !v.AdministeredDate.Valid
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

// VaccinationDetails — сведения о вакцине и о том, кто её вводил; только у
// сделанной прививки.
type VaccinationDetails struct {
	Manufacturer   *string `json:"manufacturer,omitempty"`
	BatchNumber    *string `json:"batch_number,omitempty"`
	BatchExpiresOn *string `json:"batch_expires_on,omitempty"`
	Clinic         *string `json:"clinic,omitempty"`
	Veterinarian   *string `json:"veterinarian,omitempty"`
}

// VaccinationReminders — напоминания запланированной прививки: самой записи
// либо следующей, создаваемой по next_date.
type VaccinationReminders struct {
	AddReminder    *bool                             `json:"add_reminder,omitempty"`
	ReminderTime   *string                           `json:"reminder_time,omitempty"`
	ReminderRepeat *string                           `json:"reminder_repeat,omitempty"`
	ExtraReminders []VaccinationExtraReminderRequest `json:"extra_reminders,omitempty"`
}

// VaccinationReminderSnapshot — напоминания, снятые отметкой «выполнено».
type VaccinationReminderSnapshot struct {
	AddReminder    bool                              `json:"add_reminder"`
	ReminderTime   string                            `json:"reminder_time,omitempty"`
	ReminderRepeat string                            `json:"reminder_repeat,omitempty"`
	ExtraReminders []VaccinationExtraReminderRequest `json:"extra_reminders,omitempty"`
}

// CreateVaccinationRequest — тело запроса POST /pet/{id}/vaccinations. Задаётся
// ровно одна из дат: administered_date (сделанная) или scheduled_date
// (запланированная).
type CreateVaccinationRequest struct {
	Name             string  `json:"name"`
	ScheduledDate    *string `json:"scheduled_date,omitempty"`
	AdministeredDate *string `json:"administered_date,omitempty"`
	AdministeredTime *string `json:"administered_time,omitempty"`
	// NextDate — плановая дата следующей прививки (только у сделанной).
	NextDate *string `json:"next_date,omitempty"`
	// PlannedID — запланированная прививка того же питомца, которой является
	// вносимая: вместо новой записи отмечается она.
	PlannedID *string `json:"planned_id,omitempty"`
	VaccinationDetails
	VaccinationReminders
}

// VaccinationBulkPet — питомец массового создания.
type VaccinationBulkPet struct {
	PetID     string  `json:"pet_id"`
	PlannedID *string `json:"planned_id,omitempty"`
}

// CreateVaccinationBulkRequest — тело запроса POST /vaccinations/bulk.
type CreateVaccinationBulkRequest struct {
	Pets []VaccinationBulkPet `json:"pets"`
	CreateVaccinationRequest
}

// VaccinationNext — следующая прививка, созданная запросом.
type VaccinationNext struct {
	ID             string  `json:"id"`
	ReminderPlanID *string `json:"reminder_plan_id"`
}

// VaccinationLinks — связанные записи прививки в ответах на изменение.
type VaccinationLinks struct {
	AdministeredEventID *string          `json:"administered_event_id"`
	ReminderPlanID      *string          `json:"reminder_plan_id"`
	Next                *VaccinationNext `json:"next"`
}

// VaccinationCreatedResponse — тело ответа 201 POST /pet/{id}/vaccinations.
type VaccinationCreatedResponse struct {
	ID string `json:"id"`
	VaccinationLinks
}

// VaccinationBulkItemResponse — элемент ответа массового создания.
type VaccinationBulkItemResponse struct {
	PetID string `json:"pet_id"`
	ID    string `json:"id"`
	VaccinationLinks
}

// VaccinationBulkResponse — тело ответа 201 POST /vaccinations/bulk.
type VaccinationBulkResponse struct {
	Items []VaccinationBulkItemResponse `json:"items"`
}

// CompleteVaccinationsRequest — тело запроса POST /vaccinations/complete.
type CompleteVaccinationsRequest struct {
	IDs           []string `json:"ids"`
	PerformedDate string   `json:"performed_date"`
	PerformedTime *string  `json:"performed_time,omitempty"`
	NextDate      *string  `json:"next_date,omitempty"`
	VaccinationDetails
	VaccinationReminders
}

// CompleteVaccinationItem — отмеченная прививка в ответе.
type CompleteVaccinationItem struct {
	ID                  string           `json:"id"`
	AdministeredEventID string           `json:"administered_event_id"`
	Next                *VaccinationNext `json:"next"`
}

// CompleteVaccinationsResponse — тело ответа POST /vaccinations/complete.
type CompleteVaccinationsResponse struct {
	Items []CompleteVaccinationItem `json:"items"`
}

// UncompleteVaccinationResponse — тело ответа POST /vaccinations/{id}/uncomplete.
type UncompleteVaccinationResponse struct {
	ReminderPlanID *string `json:"reminder_plan_id"`
}

// UpdateVaccinationRequest — тело запроса PATCH /vaccinations/{id}. Очищаемые
// поля (administered_time, поля сведений) передаются пустой строкой; явный JSON
// null хендлер приводит к "".
type UpdateVaccinationRequest struct {
	Name             *string `json:"name,omitempty"`
	ScheduledDate    *string `json:"scheduled_date,omitempty"`
	AdministeredDate *string `json:"administered_date,omitempty"`
	AdministeredTime *string `json:"administered_time,omitempty"`
	NextDate         *string `json:"next_date,omitempty"`
	AddReminder      *bool   `json:"add_reminder,omitempty"`
	ReminderTime     *string `json:"reminder_time,omitempty"`
	ReminderRepeat   *string `json:"reminder_repeat,omitempty"`
	// ExtraReminders — полный итоговый набор; nil — не менять.
	ExtraReminders *[]VaccinationExtraReminderRequest `json:"extra_reminders,omitempty"`
	// ShiftExtraReminders — при смене scheduled_date сдвинуть дополнительные
	// напоминания на столько же дней («Отложить»).
	ShiftExtraReminders *bool `json:"shift_extra_reminders,omitempty"`
	VaccinationDetails
}

type VaccinationResponse struct {
	ID               string  `json:"id"`
	PetID            string  `json:"pet_id"`
	Name             string  `json:"name"`
	ScheduledDate    *string `json:"scheduled_date,omitempty"`
	AdministeredDate *string `json:"administered_date,omitempty"`
	AdministeredTime *string `json:"administered_time,omitempty"`
	// ReminderTime и ReminderRepeat — время и повтор напоминания на плановую
	// дату; повтор none, если напоминания нет.
	ReminderTime          *string                            `json:"reminder_time,omitempty"`
	ReminderRepeat        string                             `json:"reminder_repeat"`
	PreviousVaccinationID *string                            `json:"previous_vaccination_id,omitempty"`
	HasSuccessor          bool                               `json:"has_successor"`
	BatchID               *string                            `json:"batch_id,omitempty"`
	Manufacturer          *string                            `json:"manufacturer,omitempty"`
	BatchNumber           *string                            `json:"batch_number,omitempty"`
	BatchExpiresOn        *string                            `json:"batch_expires_on,omitempty"`
	Clinic                *string                            `json:"clinic,omitempty"`
	Veterinarian          *string                            `json:"veterinarian,omitempty"`
	AdministeredEventID   *string                            `json:"administered_event_id,omitempty"`
	ReminderPlanID        *string                            `json:"reminder_plan_id,omitempty"`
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
