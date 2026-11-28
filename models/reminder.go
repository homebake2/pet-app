package models

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Значения reminder_plan.source (ReminderSourceEnum).
const (
	ReminderSourceManual     = "manual"
	ReminderSourceMedication = "medication"
	// ReminderSourceVaccination — основное напоминание на следующую
	// вакцинацию (id = vaccination.next_plan_id).
	ReminderSourceVaccination = "vaccination"
	// ReminderSourceVaccinationExtra — дополнительное напоминание
	// вакцинации (source_id = id вакцинации).
	ReminderSourceVaccinationExtra = "vaccination_extra"
	// ReminderSourceVetVisit — напоминание запланированного визита
	// (source_id = id визита).
	ReminderSourceVetVisit = "vet_visit"
)

// IsVaccinationReminderSource сообщает, что источник настроек — запись
// вакцинации (основное либо дополнительное напоминание).
func IsVaccinationReminderSource(source string) bool {
	return source == ReminderSourceVaccination || source == ReminderSourceVaccinationExtra
}

// Значения reminder_plan.frequency_type (ReminderFrequencyTypeEnum).
const (
	ReminderFrequencyOnce         = "once"
	ReminderFrequencyDaily        = "daily"
	ReminderFrequencySpecificDays = "specific_days"
	ReminderFrequencyEveryNDays   = "every_n_days"
)

// Значения reminder.close_reason.
const (
	ReminderCloseDone     = "done"
	ReminderCloseSkipped  = "skipped"
	ReminderCloseDeleted  = "deleted"
	ReminderCloseReplaced = "replaced"
)

const (
	// ReminderMaxMomentsPerOperation — потолок числа напоминаний, которые
	// создаёт одна операция расчёта расписания (создание, пересоздание).
	ReminderMaxMomentsPerOperation = 60
	// ReminderMaxTimesCount — максимум времён суток в расписании.
	ReminderMaxTimesCount = 4
	// ReminderScheduleNoMatchLookaheadDays — защита от бесконечного
	// перебора: если без end_date в пределах этого числа дней от start_date
	// не нашлось ни одной подходящей даты, перебор прекращается.
	ReminderScheduleNoMatchLookaheadDays = 730
	// ReminderNotesMaxLen — максимальная длина notes настроек и напоминания.
	ReminderNotesMaxLen = 500
	// ReminderFilesMaxCount — суммарный лимит файлов, видимых у одного
	// напоминания (файлы настроек + собственные файлы напоминания).
	ReminderFilesMaxCount = 10
	// ReminderUpcomingMaxLimit/DefaultLimit — limit GET /reminders/upcoming.
	ReminderUpcomingMaxLimit     = 64
	ReminderUpcomingDefaultLimit = 64
	// PetReminderUpcomingMaxLimit/DefaultLimit — limit
	// GET /pet/{id}/reminders/upcoming.
	PetReminderUpcomingMaxLimit     = 10
	PetReminderUpcomingDefaultLimit = 3
)

var allowedReminderFrequencyTypes = map[string]bool{
	ReminderFrequencyOnce:         true,
	ReminderFrequencyDaily:        true,
	ReminderFrequencySpecificDays: true,
	ReminderFrequencyEveryNDays:   true,
}

// IsValidReminderFrequencyType проверяет значение ReminderFrequencyTypeEnum.
func IsValidReminderFrequencyType(v string) bool {
	return allowedReminderFrequencyTypes[v]
}

// ReminderPlanDB — строка reminder_plan (настройки напоминания).
type ReminderPlanDB struct {
	ID uuid.UUID
	// UserID — владелец настроек; питомцы настроек хранятся в
	// reminder_plan_pet.
	UserID        uuid.UUID
	Source        string
	SourceID      uuid.NullUUID
	Type          string
	Value         json.RawMessage
	Notes         sql.NullString
	FrequencyType string
	// Weekdays — nil означает NULL в БД.
	Weekdays     []int
	IntervalDays sql.NullInt64
	// Times — значения 'HH:mm' (либо 'HH:mm:ss', если секунды не нулевые).
	Times     []string
	StartDate time.Time
	EndDate   sql.NullTime
	TZ        string
	CreatedAt time.Time
	// RepeatIntervalDays — повтор напоминания на следующую вакцинацию (1, 2
	// или 3 дня); только у source = vaccination.
	RepeatIntervalDays sql.NullInt64
}

// ReminderDB — строка reminder (один момент расписания).
type ReminderDB struct {
	ID          uuid.UUID
	PlanID      uuid.UUID
	RemindAt    time.Time
	Notes       sql.NullString
	ClosedAt    sql.NullTime
	CloseReason sql.NullString
	FactEventID uuid.NullUUID
}

// ReminderMoment — рассчитанный момент расписания, из которого
// материализуется строка reminder.
type ReminderMoment struct {
	RemindAt time.Time
	// Notes — собственная заметка напоминания (например, доза по времени
	// приёма лекарства); nil — заметка настроек.
	Notes *string
}

// ReminderPlanRequest — тело запроса POST /reminder-plans и поле plan
// запроса POST /reminders/{id}/detach.
type ReminderPlanRequest struct {
	ID            string          `json:"id"`
	PetIDs        []string        `json:"pet_ids"`
	Type          string          `json:"type"`
	Value         json.RawMessage `json:"value"`
	Notes         *string         `json:"notes,omitempty"`
	FrequencyType string          `json:"frequency_type"`
	Weekdays      []int           `json:"weekdays,omitempty"`
	IntervalDays  *int            `json:"interval_days,omitempty"`
	Times         []string        `json:"times"`
	StartDate     string          `json:"start_date"`
	EndDate       *string         `json:"end_date,omitempty"`
}

// UpdateReminderPlanRequest — тело запроса PATCH /reminder-plans/{id}.
// EndDate различает «поле не передано» и «передан null» (без даты
// окончания): для проверки, что поля расписания переданы целиком.
type UpdateReminderPlanRequest struct {
	// PetIDs — если передан, желаемый полный набор питомцев настроек
	// (только source=manual).
	PetIDs        *[]string             `json:"pet_ids,omitempty"`
	Type          *string               `json:"type,omitempty"`
	Value         *json.RawMessage      `json:"value,omitempty"`
	Notes         *string               `json:"notes,omitempty"`
	FrequencyType *string               `json:"frequency_type,omitempty"`
	Weekdays      *[]int                `json:"weekdays,omitempty"`
	IntervalDays  *int                  `json:"interval_days,omitempty"`
	Times         *[]string             `json:"times,omitempty"`
	StartDate     *string               `json:"start_date,omitempty"`
	EndDate       OptionalField[string] `json:"end_date,omitzero"`
	// RepeatIntervalDays/Repeat не принимаются: повтор напоминания вакцинации
	// меняется только записью вакцинации (поля нужны, чтобы отклонить их 400).
	RepeatIntervalDays *json.RawMessage `json:"repeat_interval_days,omitempty"`
	Repeat             *json.RawMessage `json:"repeat,omitempty"`
	// ReminderID — напоминание настроек, открытое на клиенте; само по себе не
	// считается полем обновления.
	ReminderID *string `json:"reminder_id,omitempty"`
}

// UpdateReminderPlanResponse — тело ответа PATCH /reminder-plans/{id}.
// ReminderID — id напоминания, представляющего переданное reminder_id после
// изменения; null, если оно не передано, не принадлежит настройкам, закрыто
// или удалено.
type UpdateReminderPlanResponse struct {
	ReminderID *string `json:"reminder_id"`
}

// ReminderRef — элемент reminders в ReminderPlanResponse.
type ReminderRef struct {
	ID       string `json:"id"`
	RemindAt string `json:"remind_at"`
}

// ReminderPlanResponse — тело ответа ReminderPlanResponse.
type ReminderPlanResponse struct {
	ID            string          `json:"id"`
	Pets          []EventPetRef   `json:"pets"`
	Type          string          `json:"type"`
	Value         json.RawMessage `json:"value"`
	Notes         *string         `json:"notes"`
	FrequencyType string          `json:"frequency_type"`
	Weekdays      *[]int          `json:"weekdays"`
	IntervalDays  *int            `json:"interval_days"`
	Times         []string        `json:"times"`
	StartDate     string          `json:"start_date"`
	EndDate       *string         `json:"end_date"`
	Source        string          `json:"source"`
	SourceID      *string         `json:"source_id"`
	SourceTitle   *string         `json:"source_title"`
	Reminders     []ReminderRef   `json:"reminders"`
	Files         []EventFileItem `json:"files"`
	// FutureRemindersWithFilesCount — число незавершённых напоминаний с
	// remind_at > now(), у которых есть собственные файлы.
	FutureRemindersWithFilesCount int `json:"future_reminders_with_files_count"`
	// Author — пользователь, создавший настройки; null, если питомцем
	// пользуется один человек.
	Author *EventAuthor `json:"author"`
}

// ReminderResponse — тело ответа GET /reminders/{id}.
type ReminderResponse struct {
	ID                string          `json:"id"`
	PlanID            string          `json:"plan_id"`
	RemindAt          string          `json:"remind_at"`
	Type              string          `json:"type"`
	Value             json.RawMessage `json:"value"`
	Notes             *string         `json:"notes"`
	Pets              []EventPetRef   `json:"pets"`
	PlanSource        string          `json:"plan_source"`
	PlanSourceTitle   *string         `json:"plan_source_title"`
	FrequencyType     string          `json:"frequency_type"`
	Weekdays          *[]int          `json:"weekdays"`
	IntervalDays      *int            `json:"interval_days"`
	Times             []string        `json:"times"`
	StartDate         string          `json:"start_date"`
	EndDate           *string         `json:"end_date"`
	PlanFiles         []EventFileItem `json:"plan_files"`
	Files             []EventFileItem `json:"files"`
	PlanUnclosedCount int             `json:"plan_unclosed_count"`
	// Author — пользователь, создавший настройки напоминания; null, если
	// питомцем пользуется один человек.
	Author *EventAuthor `json:"author"`
}

// CompleteReminderRequest — тело запроса POST /reminders/{id}/complete.
type CompleteReminderRequest struct {
	Done *bool `json:"done"`
	// PerformedDate/PerformedTime — дата и время фактического выполнения (в
	// поясе настроек); только при done = true. Без PerformedDate фактом служит
	// момент напоминания; с датой без времени факт создаётся без времени.
	PerformedDate *string `json:"performed_date,omitempty"`
	PerformedTime *string `json:"performed_time,omitempty"`
}

// CompleteReminderResponse — тело ответа POST /reminders/{id}/complete.
type CompleteReminderResponse struct {
	FactEventID *string `json:"fact_event_id"`
}

// DetachReminderRequest — тело запроса POST /reminders/{id}/detach: ровно
// одно из event и plan.
type DetachReminderRequest struct {
	Event *CreateEventRequest  `json:"event,omitempty"`
	Plan  *ReminderPlanRequest `json:"plan,omitempty"`
}

// DetachReminderResponse — тело ответа POST /reminders/{id}/detach.
type DetachReminderResponse struct {
	Event *EventResponse        `json:"event,omitempty"`
	Plan  *ReminderPlanResponse `json:"plan,omitempty"`
}

// UpcomingReminderItem — элемент items ответа GET /reminders/upcoming.
type UpcomingReminderItem struct {
	ID       string        `json:"id"`
	PlanID   string        `json:"plan_id"`
	RemindAt string        `json:"remind_at"`
	Pets     []EventPetRef `json:"pets"`
	Type     string        `json:"type"`
	// Value — value настроек напоминания: по нему клиент собирает текст
	// локального уведомления.
	Value json.RawMessage `json:"value"`
	// RepeatIndex — 0 у самого напоминания, 1..14 у его повторов.
	RepeatIndex int `json:"repeat_index"`
	// RemainingAfter — сколько напоминаний набора лекарства остаётся после
	// этого, если расписание продолжается дальше созданных и их не больше 5.
	RemainingAfter *int `json:"remaining_after"`
}

// UpcomingRemindersResponse — тело ответа GET /reminders/upcoming.
type UpcomingRemindersResponse struct {
	Items []UpcomingReminderItem `json:"items"`
}

// PetUpcomingReminderItem — элемент items ответа
// GET /pet/{id}/reminders/upcoming.
type PetUpcomingReminderItem struct {
	ID       string `json:"id"`
	PlanID   string `json:"plan_id"`
	RemindAt string `json:"remind_at"`
	Type     string `json:"type"`
}

// PetUpcomingRemindersResponse — тело ответа
// GET /pet/{id}/reminders/upcoming.
type PetUpcomingRemindersResponse struct {
	Items []PetUpcomingReminderItem `json:"items"`
}
