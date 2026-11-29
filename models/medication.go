package models

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Ограничения лекарства; длины текстов — в символах.
const (
	MedicationNameMaxLen      = 100
	MedicationDosageMaxLen    = 100
	MedicationNoteMaxLen      = 1000
	MedicationDoseNoteMaxLen  = 100
	MedicationMinIntervalDays = 2
	MedicationMaxIntervalDays = 365
	MedicationMinWeekday      = 1
	MedicationMaxWeekday      = 7
	MedicationMaxTimesCount   = 4
	MedicationMaxStages       = 6
	MedicationMaxStageDays    = 365
)

// Значения MedicationFrequencyTypeEnum — частота этапа расписания.
// «По необходимости» — не частота, а признак as_needed лекарства.
const (
	MedicationFrequencyDaily        = "daily"
	MedicationFrequencySpecificDays = "specific_days"
	MedicationFrequencyEveryNDays   = "every_n_days"
)

// MedicationTimeSlot — время приёма в день с необязательной собственной дозой
// (без неё действует дозировка лекарства).
type MedicationTimeSlot struct {
	Time     string  `json:"time"`
	DoseNote *string `json:"dose_note,omitempty"`
}

// MedicationStage — этап расписания. Этапы идут подряд: первый начинается в
// start_date, каждый следующий — на следующий день после предыдущего.
// DurationDays задан у всех этапов, кроме последнего: его конец задаёт
// end_date лекарства. Те же структуры хранятся в medication.stages (jsonb).
type MedicationStage struct {
	FrequencyType string               `json:"frequency_type"`
	Weekdays      []int                `json:"weekdays,omitempty"`
	IntervalDays  *int                 `json:"interval_days,omitempty"`
	Times         []MedicationTimeSlot `json:"times"`
	DurationDays  *int                 `json:"duration_days,omitempty"`
}

// MedicationSchedule — схема приёма: «по необходимости» (без дат и этапов)
// либо этапы начиная с StartDate. Даты — календарные (полночь UTC).
type MedicationSchedule struct {
	AsNeeded  bool
	StartDate sql.NullTime
	EndDate   sql.NullTime
	Stages    []MedicationStage
}

// MedicationDB — строка medication.
type MedicationDB struct {
	ID     uuid.UUID
	PetID  uuid.UUID
	Name   string
	Dosage string
	MedicationSchedule
	// FinishedOn — дата, которой пользователь завершил приём.
	FinishedOn sql.NullTime
	// RemindersEnabled — пользователь хочет получать напоминания; исчерпание
	// набора признак не меняет.
	RemindersEnabled bool
	// ReminderPlanID — настройки набора напоминаний; NULL, если набора нет.
	ReminderPlanID uuid.NullUUID
	// VetVisitID — визит назначения; не задан, если визит удалён.
	VetVisitID uuid.NullUUID
	Note       sql.NullString
	DeletedAt  sql.NullTime
	CreatedAt  time.Time
}

// CreateMedicationRequest — тело POST /pet/{id}/medications.
type CreateMedicationRequest struct {
	Name         string            `json:"name"`
	Dosage       string            `json:"dosage"`
	AsNeeded     *bool             `json:"as_needed"`
	StartDate    *string           `json:"start_date,omitempty"`
	Stages       []MedicationStage `json:"stages,omitempty"`
	EndDate      *string           `json:"end_date,omitempty"`
	Note         *string           `json:"note,omitempty"`
	DiseaseIDs   []string          `json:"disease_ids,omitempty"`
	AllergyIDs   []string          `json:"allergy_ids,omitempty"`
	VetVisitID   *string           `json:"vet_visit_id,omitempty"`
	AddReminders *bool             `json:"add_reminders,omitempty"`
}

// UpdateMedicationRequest — тело PATCH /medications/{id}. Отсутствующее поле
// и null не меняют значение, кроме end_date, где null убирает дату окончания.
// note и vet_visit_id очищаются "". Stages передаётся целиком.
type UpdateMedicationRequest struct {
	Name                *string               `json:"name,omitempty"`
	Dosage              *string               `json:"dosage,omitempty"`
	AsNeeded            *bool                 `json:"as_needed,omitempty"`
	StartDate           *string               `json:"start_date,omitempty"`
	Stages              *[]MedicationStage    `json:"stages,omitempty"`
	EndDate             OptionalField[string] `json:"end_date,omitzero"`
	Note                *string               `json:"note,omitempty"`
	DiseaseIDs          *[]string             `json:"disease_ids,omitempty"`
	AllergyIDs          *[]string             `json:"allergy_ids,omitempty"`
	VetVisitID          *string               `json:"vet_visit_id,omitempty"`
	RegenerateReminders *bool                 `json:"regenerate_reminders,omitempty"`
}

// FinishMedicationRequest — тело POST /medications/{id}/finish.
type FinishMedicationRequest struct {
	Date string `json:"date"`
}

// MedicationReminders — состояние напоминаний лекарства.
type MedicationReminders struct {
	Enabled   bool `json:"enabled"`
	Remaining int  `json:"remaining"`
	CanAdd    int  `json:"can_add"`
}

type MedicationResponse struct {
	ID           string            `json:"id"`
	PetID        string            `json:"pet_id"`
	Name         string            `json:"name"`
	Dosage       string            `json:"dosage"`
	AsNeeded     bool              `json:"as_needed"`
	StartDate    *string           `json:"start_date"`
	EndDate      *string           `json:"end_date"`
	Stages       []MedicationStage `json:"stages"`
	FinishedOn   *string           `json:"finished_on"`
	IsCompleted  bool              `json:"is_completed"`
	NextDose     *string           `json:"next_dose"`
	LastIntakeAt *string           `json:"last_intake_at"`
	// TodayIntakesCount — число фактов приёма за текущий день в поясе запроса.
	TodayIntakesCount int                 `json:"today_intakes_count"`
	ReminderPlanID    *string             `json:"reminder_plan_id"`
	Reminders         MedicationReminders `json:"reminders"`
	DiseaseIDs        []string            `json:"disease_ids"`
	AllergyIDs        []string            `json:"allergy_ids"`
	VetVisitID        *string             `json:"vet_visit_id"`
	Note              *string             `json:"note,omitempty"`
	FilesCount        int                 `json:"files_count"`
	// CreatedAt — момент создания записи (RFC 3339).
	CreatedAt string `json:"created_at"`
	// Author — пользователь, создавший запись; null, пока питомцем пользуется
	// один человек.
	Author *EventAuthor `json:"author"`
}

type MedicationListResponse struct {
	Items []MedicationResponse `json:"items"`
}

type MedicationDetailResponse struct {
	MedicationResponse
	Files []EventFileItem `json:"files"`
}
