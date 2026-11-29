package models

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Ограничения визита к ветеринару; длины текстов — в символах.
const (
	VetVisitReasonMaxLen = 200
	VetVisitClinicMaxLen = 200
	VetVisitNoteMaxLen   = 1000
	VetVisitMaxCost      = 10000000
	VetVisitMaxReminders = 3
	// VetPassportMaxDiseaseLinks — максимум болезней у визита и у лекарства.
	VetPassportMaxDiseaseLinks = 10
	// VetPassportMaxAllergyLinks — максимум аллергий у визита и у лекарства.
	VetPassportMaxAllergyLinks = 10
)

// VetVisitDB — строка vet_visit.
type VetVisitDB struct {
	ID        uuid.UUID
	PetID     uuid.UUID
	VisitDate time.Time
	// VisitTime — местное время приёма 'HH:MM'; не задано, если не указано.
	VisitTime sql.NullString
	Reason    string
	Clinic    sql.NullString
	Cost      sql.NullFloat64
	Note      sql.NullString
	// PreviousVisitID — визит, повторным к которому является этот; не задан,
	// если тот удалён.
	PreviousVisitID uuid.NullUUID
	// CompletedAt задан у состоявшегося визита.
	CompletedAt sql.NullTime
	// EventID — факт визита (в том числе уже удалённый из календаря).
	EventID uuid.NullUUID
	// VisibleEventID — факт визита, если он не удалён и относится к питомцу
	// визита.
	VisibleEventID uuid.NullUUID
	DeletedAt      sql.NullTime
}

// VetVisitReminderInput — элемент reminders запросов визита: момент местного
// времени пояса tz. PlanID задаётся в PATCH у сохраняемого напоминания.
type VetVisitReminderInput struct {
	PlanID *string `json:"plan_id,omitempty"`
	Date   string  `json:"date"`
	Time   string  `json:"time"`
}

// VetVisitReminder — незавершённое напоминание визита в ответе.
type VetVisitReminder struct {
	PlanID string `json:"plan_id"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

// VetVisitNewDisease — болезнь, создаваемая вместе с визитом.
type VetVisitNewDisease struct {
	Name string `json:"name"`
}

// VetVisitFollowUp — повторный приём.
type VetVisitFollowUp struct {
	VisitDate string                  `json:"visit_date"`
	VisitTime *string                 `json:"visit_time,omitempty"`
	Reminders []VetVisitReminderInput `json:"reminders,omitempty"`
}

// CreateVetVisitRequest — тело POST /pet/{id}/vet-visits.
type CreateVetVisitRequest struct {
	VisitDate  string                  `json:"visit_date"`
	VisitTime  *string                 `json:"visit_time,omitempty"`
	Reason     string                  `json:"reason"`
	Clinic     *string                 `json:"clinic,omitempty"`
	Cost       *float64                `json:"cost,omitempty"`
	Note       *string                 `json:"note,omitempty"`
	DiseaseIDs []string                `json:"disease_ids,omitempty"`
	AllergyIDs []string                `json:"allergy_ids,omitempty"`
	NewDisease *VetVisitNewDisease     `json:"new_disease,omitempty"`
	Reminders  []VetVisitReminderInput `json:"reminders,omitempty"`
	FollowUp   *VetVisitFollowUp       `json:"follow_up,omitempty"`
}

// UpdateVetVisitRequest — тело PATCH /vet-visits/{id}. Отсутствующее поле не
// меняется; visit_time, clinic и note очищаются "", cost — явным null.
// DiseaseIDs, AllergyIDs и Reminders — полные новые списки (nil — не менять).
type UpdateVetVisitRequest struct {
	VisitDate  *string                  `json:"visit_date,omitempty"`
	VisitTime  *string                  `json:"visit_time,omitempty"`
	Reason     *string                  `json:"reason,omitempty"`
	Clinic     *string                  `json:"clinic,omitempty"`
	Cost       OptionalField[float64]   `json:"cost,omitzero"`
	Note       *string                  `json:"note,omitempty"`
	DiseaseIDs *[]string                `json:"disease_ids,omitempty"`
	AllergyIDs *[]string                `json:"allergy_ids,omitempty"`
	NewDisease *VetVisitNewDisease      `json:"new_disease,omitempty"`
	Reminders  *[]VetVisitReminderInput `json:"reminders,omitempty"`
	FollowUp   *VetVisitFollowUp        `json:"follow_up,omitempty"`
}

type VetVisitResponse struct {
	ID              string             `json:"id"`
	PetID           string             `json:"pet_id"`
	VisitDate       string             `json:"visit_date"`
	VisitTime       *string            `json:"visit_time"`
	Reason          string             `json:"reason"`
	Clinic          *string            `json:"clinic,omitempty"`
	Cost            *float64           `json:"cost"`
	Note            *string            `json:"note,omitempty"`
	DiseaseIDs      []string           `json:"disease_ids"`
	AllergyIDs      []string           `json:"allergy_ids"`
	PreviousVisitID *string            `json:"previous_visit_id"`
	CompletedAt     *string            `json:"completed_at"`
	EventID         *string            `json:"event_id"`
	Reminders       []VetVisitReminder `json:"reminders"`
	FilesCount      int                `json:"files_count"`
	// Author — пользователь, создавший запись; null, пока питомцем пользуется
	// один человек.
	Author *EventAuthor `json:"author"`
}

type VetVisitListResponse struct {
	Items []VetVisitResponse `json:"items"`
}

type VetVisitDetailResponse struct {
	VetVisitResponse
	Files []EventFileItem `json:"files"`
}

// CompleteVetVisitResponse — тело ответа POST /vet-visits/{id}/complete.
type CompleteVetVisitResponse struct {
	EventID string `json:"event_id"`
}
