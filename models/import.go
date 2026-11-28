package models

import "encoding/json"

// ImportLocalDataPet — элемент pets[] в теле запроса POST /import/local-data.
// Набор полей питомца совпадает с CreatePetRequest, дополнен local_id —
// клиентским временным ключом ссылки, используемым только внутри этого
// запроса (не сохраняется на сервере).
type ImportLocalDataPet struct {
	LocalID    string  `json:"local_id"`
	Name       string  `json:"name"`
	Gender     *string `json:"gender,omitempty"`
	Species    string  `json:"species"`
	BirthDate  *string `json:"birth_date,omitempty"`
	Color      *string `json:"color,omitempty"`
	Sterilized *bool   `json:"sterilized,omitempty"`
	Habitation *string `json:"habitation,omitempty"`
	Notes      *string `json:"notes,omitempty"`
	Breed      *string `json:"breed,omitempty"`
	// BreedCustom — собственное название породы, допустимо только при
	// breed = "other".
	BreedCustom *string `json:"breed_custom,omitempty"`
	// Профильные поля питомца по видам, опционально (см. «Профильные поля
	// питомца по видам», паритет сущностей при переносе).
	Microchipped     *bool    `json:"microchipped,omitempty"`
	MicrochipNumber  *string  `json:"microchip_number,omitempty"`
	Ringed           *bool    `json:"ringed,omitempty"`
	RingNumber       *string  `json:"ring_number,omitempty"`
	UVLampRequired   *bool    `json:"uv_lamp_required,omitempty"`
	WaterType        *string  `json:"water_type,omitempty"`
	EnclosureVolumeL *float64 `json:"enclosure_volume_l,omitempty"`
	GroupSize        *int     `json:"group_size,omitempty"`
}

// ToCreatePetRequest конвертирует элемент pets[] в тот же тип запроса, что
// принимает POST /pet, чтобы переиспользовать вставку без дублирования кода.
func (p ImportLocalDataPet) ToCreatePetRequest() CreatePetRequest {
	return CreatePetRequest{
		Name:        p.Name,
		Gender:      p.Gender,
		Species:     p.Species,
		BirthDate:   p.BirthDate,
		Color:       p.Color,
		Sterilized:  p.Sterilized,
		Habitation:  p.Habitation,
		Notes:       p.Notes,
		Breed:       p.Breed,
		BreedCustom: p.BreedCustom,

		Microchipped:     p.Microchipped,
		MicrochipNumber:  p.MicrochipNumber,
		Ringed:           p.Ringed,
		RingNumber:       p.RingNumber,
		UVLampRequired:   p.UVLampRequired,
		WaterType:        p.WaterType,
		EnclosureVolumeL: p.EnclosureVolumeL,
		GroupSize:        p.GroupSize,
	}
}

// ImportLocalDataEvent — элемент events[] в теле запроса POST /import/local-data.
// Набор полей события совпадает с CreateEventRequest; вместо pet_ids
// используются ссылки pet_local_ids (1–10 различных) на pets[].local_id этого
// же запроса.
// LocalID — клиентский временный ключ (уникальный в пределах events[]),
// используется только для сопоставления в ответе (поле events), не
// сохраняется на сервере.
type ImportLocalDataEvent struct {
	LocalID     string          `json:"local_id"`
	PetLocalIDs []string        `json:"pet_local_ids"`
	Date        string          `json:"date"`
	Type        string          `json:"type"`
	Notes       *string         `json:"notes,omitempty"`
	Value       json.RawMessage `json:"value"`
	// HasTime — false: событие без времени (Date — календарная дата
	// YYYY-MM-DDT00:00:00Z); по умолчанию true.
	HasTime *bool `json:"has_time,omitempty"`
	// MedicationLocalID — local_id лекарства того же запроса (факт приёма или
	// покупка).
	MedicationLocalID *string `json:"medication_local_id,omitempty"`
}

// DateOnly сообщает, что событие без времени (has_time = false).
func (e ImportLocalDataEvent) DateOnly() bool {
	return e.HasTime != nil && !*e.HasTime
}

// Fields возвращает общие поля события в том же виде, что создание через
// POST /events.
func (e ImportLocalDataEvent) Fields() EventFields {
	return EventFields{Date: e.Date, Type: e.Type, Notes: e.Notes, Value: e.Value, DateOnly: e.DateOnly()}
}

// ImportLocalDataProfile — поле profile в теле запроса POST /import/local-data.
// Набор полей совпадает с телом POST /profile.
type ImportLocalDataProfile struct {
	FirstName  string  `json:"first_name"`
	MiddleName *string `json:"middle_name,omitempty"`
	LastName   *string `json:"last_name,omitempty"`
	Email      *string `json:"email,omitempty"`
	Phone      *string `json:"phone,omitempty"`
}

// ToProfile конвертирует profile в тот же тип, что принимает POST /profile.
func (p ImportLocalDataProfile) ToProfile(userID string) Profile {
	return Profile{
		UserID:     userID,
		FirstName:  p.FirstName,
		MiddleName: p.MiddleName,
		LastName:   p.LastName,
		Email:      p.Email,
		Phone:      p.Phone,
	}
}

// ImportLocalDataRequest — тело запроса POST /import/local-data. Pets/Events
// умышленно без `omitempty`/указателя: отсутствие ключа и JSON null
// декодируются в nil-срез одинаково, и оба случая должны быть отклонены
// валидацией хендлера (поля обязательны, хоть и могут быть пустым массивом).
// ReminderPlans обязателен так же, как pets/events (может быть пустым).
// Vaccinations/Diseases/VetVisits/Allergies/Medications — опциональные
// массивы ветпаспорта (см. "Ведпаспорт — Backend"); отсутствие/null
// трактуются как "нечего переносить".
type ImportLocalDataRequest struct {
	Profile       *ImportLocalDataProfile `json:"profile"`
	Pets          []ImportLocalDataPet    `json:"pets"`
	Events        []ImportLocalDataEvent  `json:"events"`
	ReminderPlans []ImportReminderPlan    `json:"reminder_plans"`
	Vaccinations  []ImportVaccination     `json:"vaccinations,omitempty"`
	Diseases      []ImportDisease         `json:"diseases,omitempty"`
	VetVisits     []ImportVetVisit        `json:"vet_visits,omitempty"`
	Allergies     []ImportAllergy         `json:"allergies,omitempty"`
	Medications   []ImportMedication      `json:"medications,omitempty"`
}

// ImportVaccination — элемент vaccinations[] в теле запроса POST /import/local-data.
type ImportVaccination struct {
	LocalID                  string  `json:"local_id"`
	PetLocalID               string  `json:"pet_local_id"`
	Name                     string  `json:"name"`
	AdministeredDate         string  `json:"administered_date"`
	AdministeredTime         *string `json:"administered_time,omitempty"`
	NextDate                 *string `json:"next_date,omitempty"`
	AddReminderOnNext        *bool   `json:"add_reminder_on_next,omitempty"`
	AdministeredEventLocalID *string `json:"administered_event_local_id,omitempty"`
	// NextReminderPlanLocalID — ссылка на элемент reminder_plans этого же
	// запроса: уже созданные локально настройки напоминания на следующую
	// дату (сервер расписание не пересчитывает).
	NextReminderPlanLocalID *string `json:"next_reminder_plan_local_id,omitempty"`
	// CompletedAt — момент завершения (RFC 3339); не допускается вместе с
	// next_date.
	CompletedAt *string `json:"completed_at,omitempty"`
	// CompletedOn — дата фактического выполнения (YYYY-MM-DD); передаётся
	// вместе с completed_at и только с ним.
	CompletedOn *string `json:"completed_on,omitempty"`
	// PreviousVaccinationLocalID — local_id другой вакцинации того же питомца
	// из этого же запроса (предыдущая в цепочке).
	PreviousVaccinationLocalID *string `json:"previous_vaccination_local_id,omitempty"`
	// Сведения о вакцине и о том, кто её вводил.
	Manufacturer   *string `json:"manufacturer,omitempty"`
	BatchNumber    *string `json:"batch_number,omitempty"`
	BatchExpiresOn *string `json:"batch_expires_on,omitempty"`
	Clinic         *string `json:"clinic,omitempty"`
	Veterinarian   *string `json:"veterinarian,omitempty"`
	// ExtraReminderPlanLocalIDs — ссылки на элементы reminder_plans этого же
	// запроса: уже созданные локально настройки дополнительных напоминаний
	// (до 5, различные, без next_reminder_plan_local_id; допустимы только при
	// заданной next_date).
	ExtraReminderPlanLocalIDs []string `json:"extra_reminder_plan_local_ids,omitempty"`
}

// ToCreateVaccinationRequest конвертирует элемент vaccinations[] в тот же
// тип запроса, что принимает POST /pet/{id}/vaccinations.
func (v ImportVaccination) ToCreateVaccinationRequest() CreateVaccinationRequest {
	return CreateVaccinationRequest{
		Name:              v.Name,
		AdministeredDate:  v.AdministeredDate,
		AdministeredTime:  v.AdministeredTime,
		NextDate:          v.NextDate,
		AddReminderOnNext: v.AddReminderOnNext,
		Manufacturer:      v.Manufacturer,
		BatchNumber:       v.BatchNumber,
		BatchExpiresOn:    v.BatchExpiresOn,
		Clinic:            v.Clinic,
		Veterinarian:      v.Veterinarian,
	}
}

// ImportDisease — элемент diseases[] в теле запроса POST /import/local-data.
type ImportDisease struct {
	LocalID       string  `json:"local_id"`
	PetLocalID    string  `json:"pet_local_id"`
	Name          string  `json:"name"`
	DiagnosedDate string  `json:"diagnosed_date"`
	Status        string  `json:"status"`
	IsChronic     *bool   `json:"is_chronic,omitempty"`
	ResolvedDate  *string `json:"resolved_date,omitempty"`
	// History — история состояний; без неё сервер записывает текущее
	// состояние с даты диагноза.
	History []DiseaseStateChange `json:"history,omitempty"`
	Note    *string              `json:"note,omitempty"`
}

func (d ImportDisease) ToCreateDiseaseRequest() CreateDiseaseRequest {
	return CreateDiseaseRequest{
		Name:          d.Name,
		DiagnosedDate: d.DiagnosedDate,
		Status:        d.Status,
		IsChronic:     d.IsChronic,
		ResolvedDate:  d.ResolvedDate,
		Note:          d.Note,
	}
}

// ImportVetVisit — элемент vet_visits[] в теле запроса POST /import/local-data.
// Ссылки *_local_id(s) указывают на элементы того же запроса и того же
// питомца.
type ImportVetVisit struct {
	LocalID              string   `json:"local_id"`
	PetLocalID           string   `json:"pet_local_id"`
	VisitDate            string   `json:"visit_date"`
	VisitTime            *string  `json:"visit_time,omitempty"`
	Reason               string   `json:"reason"`
	Clinic               *string  `json:"clinic,omitempty"`
	Cost                 *float64 `json:"cost,omitempty"`
	Note                 *string  `json:"note,omitempty"`
	DiseaseLocalIDs      []string `json:"disease_local_ids,omitempty"`
	PreviousVisitLocalID *string  `json:"previous_visit_local_id,omitempty"`
	ReminderPlanLocalIDs []string `json:"reminder_plan_local_ids,omitempty"`
	CompletedAt          *string  `json:"completed_at,omitempty"`
	// EventLocalID — факт визита из events[]; только вместе с completed_at.
	EventLocalID *string `json:"event_local_id,omitempty"`
}

func (v ImportVetVisit) ToCreateVetVisitRequest() CreateVetVisitRequest {
	return CreateVetVisitRequest{
		VisitDate: v.VisitDate,
		VisitTime: v.VisitTime,
		Reason:    v.Reason,
		Clinic:    v.Clinic,
		Cost:      v.Cost,
		Note:      v.Note,
	}
}

// ImportAllergy — элемент allergies[] в теле запроса POST /import/local-data.
type ImportAllergy struct {
	LocalID      string  `json:"local_id"`
	PetLocalID   string  `json:"pet_local_id"`
	Allergen     string  `json:"allergen"`
	Reaction     *string `json:"reaction,omitempty"`
	DetectedDate *string `json:"detected_date,omitempty"`
	Severity     string  `json:"severity"`
	Note         *string `json:"note,omitempty"`
}

func (a ImportAllergy) ToCreateAllergyRequest() CreateAllergyRequest {
	return CreateAllergyRequest{
		Allergen:     a.Allergen,
		Reaction:     a.Reaction,
		DetectedDate: a.DetectedDate,
		Severity:     a.Severity,
		Note:         a.Note,
	}
}

// ImportMedication — элемент medications[] в теле запроса POST /import/local-data.
// ReminderPlanLocalID ссылается на элемент reminder_plans[] этого же запроса:
// набор напоминаний создан клиентом локально, сервер переносит ровно его, а
// не рассчитывает расписание заново.
type ImportMedication struct {
	LocalID             string            `json:"local_id"`
	PetLocalID          string            `json:"pet_local_id"`
	Name                string            `json:"name"`
	Dosage              string            `json:"dosage"`
	AsNeeded            *bool             `json:"as_needed"`
	StartDate           *string           `json:"start_date,omitempty"`
	Stages              []MedicationStage `json:"stages,omitempty"`
	EndDate             *string           `json:"end_date,omitempty"`
	FinishedOn          *string           `json:"finished_on,omitempty"`
	RemindersEnabled    *bool             `json:"reminders_enabled,omitempty"`
	DiseaseLocalIDs     []string          `json:"disease_local_ids,omitempty"`
	VetVisitLocalID     *string           `json:"vet_visit_local_id,omitempty"`
	Note                *string           `json:"note,omitempty"`
	ReminderPlanLocalID *string           `json:"reminder_plan_local_id,omitempty"`
}

// ImportReminder — элемент reminders[] настроек напоминания в теле запроса
// POST /import/local-data: незавершённое локальное напоминание.
type ImportReminder struct {
	LocalID  string  `json:"local_id"`
	RemindAt string  `json:"remind_at"`
	Notes    *string `json:"notes,omitempty"`
}

// ImportReminderPlan — элемент reminder_plans[] в теле запроса
// POST /import/local-data.
type ImportReminderPlan struct {
	LocalID       string          `json:"local_id"`
	PetLocalIDs   []string        `json:"pet_local_ids"`
	Type          string          `json:"type"`
	Value         json.RawMessage `json:"value"`
	Notes         *string         `json:"notes,omitempty"`
	FrequencyType string          `json:"frequency_type"`
	Weekdays      []int           `json:"weekdays,omitempty"`
	IntervalDays  *int            `json:"interval_days,omitempty"`
	Times         []string        `json:"times"`
	StartDate     string          `json:"start_date"`
	EndDate       *string         `json:"end_date,omitempty"`
	TZ            string          `json:"tz"`
	// RepeatIntervalDays — повтор напоминания на следующую вакцинацию (1, 2
	// или 3 дня); допустим только у настроек, на которые ссылается
	// next_reminder_plan_local_id вакцинации.
	RepeatIntervalDays *int             `json:"repeat_interval_days,omitempty"`
	Reminders          []ImportReminder `json:"reminders"`
}

func (m ImportMedication) ToCreateMedicationRequest() CreateMedicationRequest {
	return CreateMedicationRequest{
		Name:      m.Name,
		Dosage:    m.Dosage,
		AsNeeded:  m.AsNeeded,
		StartDate: m.StartDate,
		Stages:    m.Stages,
		EndDate:   m.EndDate,
		Note:      m.Note,
	}
}

// ImportedReminder — сопоставление local_id -> серверный id напоминания в
// ImportedReminderPlan.
type ImportedReminder struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

// ImportedReminderPlan — элемент reminder_plans ответа
// ImportLocalDataResponse: сопоставление local_id настроек и их напоминаний
// с серверными id (для последующего фонового переноса файлов).
type ImportedReminderPlan struct {
	LocalID   string             `json:"local_id"`
	ID        string             `json:"id"`
	Reminders []ImportedReminder `json:"reminders"`
}

// ImportedVaccination/ImportedDisease/ImportedVetVisit/ImportedAllergy/ImportedMedication
// — сопоставления local_id -> серверный id для соответствующих сущностей
// ветпаспорта в ответе ImportLocalDataResponse, симметрично ImportedPet.
type ImportedVaccination struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

type ImportedDisease struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

type ImportedVetVisit struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

type ImportedAllergy struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

type ImportedMedication struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

// ImportedPet — элемент поля pets ответа ImportLocalDataResponse: сопоставление
// клиентского local_id перенесённого питомца с его новым серверным id (см.
// "Импорт локальных данных — Backend", раздел 3). Используется клиентом для
// последующего фонового переноса фотографий (см. "Фотография питомца —
// Frontend (dataSource=local)").
type ImportedPet struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

// ImportedEvent — элемент поля events ответа ImportLocalDataResponse:
// сопоставление клиентского local_id перенесённого события с его новым
// серверным id (см. "Импорт локальных данных — Backend", раздел 3),
// симметрично ImportedPet. Используется клиентом для последующего фонового
// переноса файлов события (см. "Файлы события — Frontend (dataSource=local)").
type ImportedEvent struct {
	LocalID string `json:"local_id"`
	ID      string `json:"id"`
}

// ImportLocalDataResponse — тело ответа 200 OK POST /import/local-data.
type ImportLocalDataResponse struct {
	PetsImported          int                    `json:"pets_imported"`
	EventsImported        int                    `json:"events_imported"`
	ProfileImported       bool                   `json:"profile_imported"`
	Pets                  []ImportedPet          `json:"pets"`
	Events                []ImportedEvent        `json:"events"`
	VaccinationsImported  int                    `json:"vaccinations_imported"`
	DiseasesImported      int                    `json:"diseases_imported"`
	VetVisitsImported     int                    `json:"vet_visits_imported"`
	AllergiesImported     int                    `json:"allergies_imported"`
	MedicationsImported   int                    `json:"medications_imported"`
	Vaccinations          []ImportedVaccination  `json:"vaccinations"`
	Diseases              []ImportedDisease      `json:"diseases"`
	VetVisits             []ImportedVetVisit     `json:"vet_visits"`
	Allergies             []ImportedAllergy      `json:"allergies"`
	Medications           []ImportedMedication   `json:"medications"`
	ReminderPlansImported int                    `json:"reminder_plans_imported"`
	ReminderPlans         []ImportedReminderPlan `json:"reminder_plans"`
}
