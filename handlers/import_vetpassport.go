// Проверка переноса болезней, визитов, лекарств и ссылок между записями. Все
// ссылки *_local_id указывают на элементы того же запроса и того же питомца;
// ссылка в никуда — 400.
package handlers

import (
	"myauthservice/models"
	"strings"
	"time"
)

// importLinks — то, на что могут ссылаться записи Ветпаспорта запроса.
type importLinks struct {
	pets   map[string]bool
	events map[string]models.ImportLocalDataEvent
	plans  map[string]models.ImportReminderPlan
	// planReferences — настройки напоминаний, на которые уже ссылается запись:
	// источник настроек один.
	planReferences map[string]bool

	// allergies, diseases, visits, medications — питомец записи по её
	// local_id.
	allergies   map[string]string
	diseases    map[string]string
	visits      map[string]string
	medications map[string]string
}

// registerImportRecord проверяет local_id и pet_local_id элемента и
// запоминает его питомца.
func (l *importLinks) registerImportRecord(records map[string]string, localID, petLocalID, kind string) string {
	if strings.TrimSpace(localID) == "" || strings.TrimSpace(petLocalID) == "" {
		return "Поля local_id и pet_local_id обязательны (" + kind + ")"
	}
	if !l.pets[petLocalID] {
		return "Поле pet_local_id не совпадает ни с одним local_id питомцев запроса (" + kind + ")"
	}
	if _, exists := records[localID]; exists {
		return "Поле local_id должно быть уникальным в пределах запроса (" + kind + ")"
	}
	records[localID] = petLocalID
	return ""
}

// samePetRecords проверяет список ссылок на записи того же питомца: непустые,
// различные, не больше limit.
func samePetRecords(refs []string, records map[string]string, petLocalID string, limit int, field string) string {
	if len(refs) > limit {
		return "Слишком много элементов в поле " + field
	}
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if seen[ref] {
			return "Элементы поля " + field + " должны быть различными"
		}
		seen[ref] = true
		if petID, found := records[ref]; !found || petID != petLocalID {
			return "Поле " + field + " должно ссылаться на элементы этого же запроса того же питомца"
		}
	}
	return ""
}

// claimPlan проверяет настройки напоминания, на которые ссылается запись:
// существуют, принадлежат тому же питомцу (и только ему) и не заняты.
func (l *importLinks) claimPlan(localID, petLocalID, field string) (models.ImportReminderPlan, string) {
	plan, found := l.plans[localID]
	if !found {
		return plan, "Поле " + field + " не совпадает ни с одним local_id настроек напоминаний запроса"
	}
	if len(plan.PetLocalIDs) != 1 || plan.PetLocalIDs[0] != petLocalID {
		return plan, "Настройки напоминания из поля " + field + " должны принадлежать только питомцу записи"
	}
	if l.planReferences[localID] {
		return plan, "На одни настройки напоминания не может ссылаться несколько записей"
	}
	l.planReferences[localID] = true
	return plan, ""
}

func (l *importLinks) validateDisease(d models.ImportDisease) string {
	if msg := l.registerImportRecord(l.diseases, d.LocalID, d.PetLocalID, "diseases"); msg != "" {
		return msg
	}
	if msg := validateCreateDiseaseRequest(d.ToCreateDiseaseRequest()); msg != "" {
		return msg
	}
	for _, change := range d.History {
		if !models.IsValidDiseaseStatus(change.Status) || !isValidDateOnly(change.Date) {
			return "Некорректная запись истории заболевания"
		}
	}
	return ""
}

func (l *importLinks) validateVetVisit(v models.ImportVetVisit, usedEvents map[string]bool) string {
	if msg := validateCreateVetVisitRequest(v.ToCreateVetVisitRequest()); msg != "" {
		return msg
	}
	if msg := samePetRecords(v.DiseaseLocalIDs, l.diseases, v.PetLocalID, models.VetPassportMaxDiseaseLinks, "disease_local_ids"); msg != "" {
		return msg
	}
	if msg := samePetRecords(v.AllergyLocalIDs, l.allergies, v.PetLocalID, models.VetPassportMaxAllergyLinks, "allergy_local_ids"); msg != "" {
		return msg
	}
	completed := v.CompletedAt != nil && *v.CompletedAt != ""
	if completed {
		if _, err := time.Parse(time.RFC3339, *v.CompletedAt); err != nil {
			return "Некорректный формат completed_at, ожидается дата и время RFC 3339"
		}
	}
	if v.PreviousVisitLocalID != nil && *v.PreviousVisitLocalID != "" {
		previous := *v.PreviousVisitLocalID
		if petID, found := l.visits[previous]; previous == v.LocalID || !found || petID != v.PetLocalID {
			return "Поле previous_visit_local_id должно ссылаться на другой визит того же питомца этого же запроса"
		}
	}
	if len(v.ReminderPlanLocalIDs) > models.VetVisitMaxReminders {
		return "Напоминаний визита не может быть больше трёх"
	}
	if completed && len(v.ReminderPlanLocalIDs) > 0 {
		return "У состоявшегося визита не бывает напоминаний"
	}
	for _, localID := range v.ReminderPlanLocalIDs {
		plan, msg := l.claimPlan(localID, v.PetLocalID, "reminder_plan_local_ids")
		if msg != "" {
			return msg
		}
		if plan.Type != "vet_visit" || plan.FrequencyType != models.ReminderFrequencyOnce || len(plan.Reminders) != 1 {
			return "Настройки напоминания визита должны иметь type=vet_visit, частоту once и одно напоминание"
		}
	}
	if v.EventLocalID != nil && *v.EventLocalID != "" {
		if !completed {
			return "Поле event_local_id допускается только вместе с completed_at"
		}
		event, found := l.events[*v.EventLocalID]
		if !found || event.Type != "vet_visit" || len(event.PetLocalIDs) != 1 || event.PetLocalIDs[0] != v.PetLocalID {
			return "Поле event_local_id должно ссылаться на событие vet_visit того же питомца"
		}
		if usedEvents[*v.EventLocalID] {
			return "Один факт не может принадлежать нескольким визитам"
		}
		usedEvents[*v.EventLocalID] = true
	}
	return ""
}

// validateVisitChains отклоняет циклы previous_visit_local_id.
func validateVisitChains(visits []models.ImportVetVisit) string {
	previous := make(map[string]string, len(visits))
	for _, v := range visits {
		if v.PreviousVisitLocalID != nil && *v.PreviousVisitLocalID != "" {
			previous[v.LocalID] = *v.PreviousVisitLocalID
		}
	}
	// checked — визиты, чья цепочка уже пройдена без циклов.
	checked := make(map[string]bool, len(previous))
	for start := range previous {
		path := map[string]bool{}
		for current := start; current != "" && !checked[current]; current = previous[current] {
			if path[current] {
				return "Связи previous_visit_local_id образуют цикл"
			}
			path[current] = true
		}
		for id := range path {
			checked[id] = true
		}
	}
	return ""
}

// validateMedication проверяет лекарство и приводит его этапы к хранимому
// виду.
func (l *importLinks) validateMedication(m *models.ImportMedication) string {
	if msg := l.registerImportRecord(l.medications, m.LocalID, m.PetLocalID, "medications"); msg != "" {
		return msg
	}
	schedule, msg := validateCreateMedicationRequest(m.ToCreateMedicationRequest())
	if msg != "" {
		return msg
	}
	m.Stages = schedule.Stages
	if m.FinishedOn != nil && *m.FinishedOn != "" {
		finished, err := parseDateOnly(*m.FinishedOn)
		if err != nil {
			return "Некорректный формат finished_on, ожидается YYYY-MM-DD"
		}
		if schedule.StartDate.Valid && finished.Before(schedule.StartDate.Time) {
			return "Поле finished_on не может быть раньше start_date"
		}
	}
	if msg := samePetRecords(m.DiseaseLocalIDs, l.diseases, m.PetLocalID, models.VetPassportMaxDiseaseLinks, "disease_local_ids"); msg != "" {
		return msg
	}
	if msg := samePetRecords(m.AllergyLocalIDs, l.allergies, m.PetLocalID, models.VetPassportMaxAllergyLinks, "allergy_local_ids"); msg != "" {
		return msg
	}
	if m.VetVisitLocalID != nil && *m.VetVisitLocalID != "" {
		if petID, found := l.visits[*m.VetVisitLocalID]; !found || petID != m.PetLocalID {
			return "Поле vet_visit_local_id должно ссылаться на визит того же питомца этого же запроса"
		}
	}
	if m.ReminderPlanLocalID == nil || *m.ReminderPlanLocalID == "" {
		return ""
	}
	if schedule.AsNeeded {
		return "У лекарства «по необходимости» нет набора напоминаний"
	}
	plan, msg := l.claimPlan(*m.ReminderPlanLocalID, m.PetLocalID, "reminder_plan_local_id")
	if msg != "" {
		return msg
	}
	if plan.FrequencyType == models.ReminderFrequencyOnce || plan.Type != "medication" {
		return "Настройки напоминания лекарства не могут быть разовыми и должны иметь type=medication"
	}
	return ""
}

// validateEventMedications проверяет medication_local_id событий теми же
// правилами, что medication_id в POST /events.
func (l *importLinks) validateEventMedications(events []models.ImportLocalDataEvent) string {
	for _, event := range events {
		if event.MedicationLocalID == nil || *event.MedicationLocalID == "" {
			continue
		}
		petLocalID, found := l.medications[*event.MedicationLocalID]
		if !found {
			return "Поле medication_local_id не совпадает ни с одним local_id лекарств запроса"
		}
		if !importEventMedicationAllowed(event, petLocalID) {
			return "Поле medication_local_id не соответствует типу, категории или питомцам события"
		}
	}
	return ""
}

// validateVetpassport проверяет болезни, визиты, лекарства и все ссылки между
// ними. Этапы лекарств запроса приводятся к хранимому виду.
func (l *importLinks) validateVetpassport(req models.ImportLocalDataRequest) string {
	l.diseases = make(map[string]string, len(req.Diseases))
	l.visits = make(map[string]string, len(req.VetVisits))
	l.medications = make(map[string]string, len(req.Medications))

	for _, d := range req.Diseases {
		if msg := l.validateDisease(d); msg != "" {
			return msg
		}
	}
	// Все визиты регистрируются до проверки ссылок: previous_visit_local_id
	// может указывать на визит дальше по массиву.
	for _, v := range req.VetVisits {
		if msg := l.registerImportRecord(l.visits, v.LocalID, v.PetLocalID, "vet_visits"); msg != "" {
			return msg
		}
	}
	usedEvents := make(map[string]bool)
	for _, v := range req.VetVisits {
		if msg := l.validateVetVisit(v, usedEvents); msg != "" {
			return msg
		}
	}
	if msg := validateVisitChains(req.VetVisits); msg != "" {
		return msg
	}
	for i := range req.Medications {
		if msg := l.validateMedication(&req.Medications[i]); msg != "" {
			return msg
		}
	}
	// Настройки напоминания визита существуют только вместе с визитом.
	for localID, plan := range l.plans {
		if plan.Type == "vet_visit" && !l.planReferences[localID] {
			return "Настройки напоминания визита должны принадлежать визиту из vet_visits"
		}
	}
	return l.validateEventMedications(req.Events)
}
