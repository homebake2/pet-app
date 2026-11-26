package handlers

import (
	"encoding/json"
	"myauthservice/database"
	"myauthservice/eventreg"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"strings"
	"time"
)

// validateImportPet провалидирует один элемент pets[] теми же правилами,
// что и POST /pet (см. CreatePetHandler), плюс обязательность local_id.
func validateImportPet(pet models.ImportLocalDataPet) string {
	if strings.TrimSpace(pet.LocalID) == "" {
		return "Поле local_id обязательно для каждого питомца"
	}

	if strings.TrimSpace(pet.Name) == "" || strings.TrimSpace(pet.Species) == "" {
		return "Поля name и species обязательны для питомца"
	}

	if len(pet.Name) > models.PetNameMaxLen {
		return "Поле name питомца превышает допустимую длину"
	}

	if pet.Notes != nil && len(*pet.Notes) > models.PetNotesMaxLen {
		return "Поле notes питомца превышает допустимую длину"
	}

	if pet.Breed != nil && len(*pet.Breed) > models.PetBreedMaxLen {
		return "Поле breed питомца превышает допустимую длину"
	}

	if msg := models.ValidateBreedCustom(pet.Breed, pet.BreedCustom); msg != "" {
		return msg + " (питомец)"
	}

	if pet.Color != nil && len(*pet.Color) > models.PetColorMaxLen {
		return "Поле color питомца превышает допустимую длину"
	}

	if pet.Gender != nil && !models.IsValidGender(*pet.Gender) {
		return "Некорректное значение gender у питомца"
	}

	if pet.Habitation != nil && !models.IsValidHabitation(*pet.Habitation) {
		return "Некорректное значение habitation у питомца"
	}

	if pet.BirthDate != nil && !isValidBirthDate(*pet.BirthDate) {
		return "Некорректный формат birth_date у питомца, ожидается YYYY-MM-DD"
	}

	if pet.BirthDate != nil && !isBirthDateNotTooOld(*pet.BirthDate) {
		return "Поле birth_date питомца не может быть раньше, чем 500 лет назад"
	}

	if pet.BodyCondition != nil && !models.IsValidBodyCondition(*pet.BodyCondition) {
		return "Некорректное значение body_condition у питомца"
	}

	if pet.MicrochipNumber != nil && len(*pet.MicrochipNumber) > models.PetMicrochipNumberMaxLen {
		return "Поле microchip_number питомца превышает допустимую длину"
	}

	if pet.RingNumber != nil && len(*pet.RingNumber) > models.PetRingNumberMaxLen {
		return "Поле ring_number питомца превышает допустимую длину"
	}

	if pet.WaterType != nil && !models.IsValidWaterType(*pet.WaterType) {
		return "Некорректное значение water_type у питомца"
	}

	if pet.EnclosureVolumeL != nil && !isValidEnclosureVolumeL(*pet.EnclosureVolumeL) {
		return "Поле enclosure_volume_l питомца должно быть в диапазоне 0.1–5000"
	}

	if pet.GroupSize != nil && !isValidGroupSize(*pet.GroupSize) {
		return "Поле group_size питомца должно быть целым числом в диапазоне 1–10000"
	}

	return ""
}

// validateImportPetLocalIDs проверяет форму pet_local_ids элемента событий
// либо настроек напоминания: от 1 до 10 различных непустых значений.
// Принадлежность значений питомцам запроса проверяется отдельно, после того
// как собран набор local_id всех питомцев запроса. owner — родительный
// падеж вида элемента для сообщения.
func validateImportPetLocalIDs(petLocalIDs []string, owner string) string {
	if len(petLocalIDs) == 0 {
		return "Поле pet_local_ids обязательно для " + owner + " и должно содержать от 1 до 10 питомцев"
	}
	if len(petLocalIDs) > models.MaxEventPets {
		return "Поле pet_local_ids " + owner + " не должно содержать более 10 питомцев"
	}
	seen := make(map[string]bool, len(petLocalIDs))
	for _, id := range petLocalIDs {
		if strings.TrimSpace(id) == "" {
			return "Поле pet_local_ids " + owner + " содержит пустое значение"
		}
		if seen[id] {
			return "Поле pet_local_ids " + owner + " не должно содержать повторяющихся значений"
		}
		seen[id] = true
	}
	return ""
}

// importPetsForLocalIDs возвращает питомцев запроса, на которых ссылается
// pet_local_ids, в виде, пригодном для проверки применимости типа события.
// Значения вне petSpecies пропускаются — их отсутствие ловит проверка
// принадлежности.
func importPetsForLocalIDs(petLocalIDs []string, petSpecies map[string]string) []database.LinkedPet {
	pets := make([]database.LinkedPet, 0, len(petLocalIDs))
	for _, id := range petLocalIDs {
		if species, ok := petSpecies[id]; ok {
			pets = append(pets, database.LinkedPet{Species: species})
		}
	}
	return pets
}

// validateImportEvent провалидирует один элемент events[] теми же
// правилами, что и POST /events (см. CreateEventHandler), кроме проверки
// pet_local_ids по набору питомцев запроса и применимости типа к их видам —
// они выполняются отдельно, после того как собран набор питомцев запроса.
func validateImportEvent(event models.ImportLocalDataEvent) string {
	if strings.TrimSpace(event.LocalID) == "" {
		return "Поле local_id обязательно для каждого события"
	}

	if msg := validateImportPetLocalIDs(event.PetLocalIDs, "события"); msg != "" {
		return msg
	}

	if event.Date == "" || event.Type == "" || len(event.Value) == 0 {
		return "Обязательные поля события не заполнены"
	}

	if !eventreg.IsValidType(event.Type) {
		return "Некорректное значение type у события"
	}

	parsedDate, err := parseEventDate(event.Date)
	if err != nil {
		return "Некорректный формат даты события"
	}

	if msg := validateEventValue(event.Type, event.Value); msg != "" {
		return msg
	}

	if !validateNotesLength(event.Notes) {
		return "Поле notes события не должно превышать 500 символов"
	}

	if event.DateOnly() {
		return validateFactCalendarDate(parsedDate)
	}
	if msg := validateFactDate(parsedDate); msg != "" {
		return msg
	}

	return ""
}

// validateImportProfile провалидирует profile теми же правилами, что и
// POST /profile (см. CreateProfileHandler).
func validateImportProfile(profile models.ImportLocalDataProfile) string {
	if strings.TrimSpace(profile.FirstName) == "" {
		return "Поле first_name профиля обязательно"
	}

	if msg := validateProfileNameLength("first_name", profile.FirstName); msg != "" {
		return msg
	}
	if profile.MiddleName != nil {
		if msg := validateProfileNameLength("middle_name", *profile.MiddleName); msg != "" {
			return msg
		}
	}
	if profile.LastName != nil {
		if msg := validateProfileNameLength("last_name", *profile.LastName); msg != "" {
			return msg
		}
	}
	if profile.Email != nil {
		if msg := validateProfileEmail(*profile.Email); msg != "" {
			return msg
		}
	}
	if profile.Phone != nil {
		if msg := validateProfilePhone(*profile.Phone); msg != "" {
			return msg
		}
	}

	return ""
}

// validateImportVaccination провалидирует один элемент vaccinations[] теми
// же правилами, что и POST /pet/{id}/vaccinations, плюс обязательность
// local_id/pet_local_id (см. "Ведпаспорт — Backend").
func validateImportVaccination(v models.ImportVaccination) string {
	if strings.TrimSpace(v.LocalID) == "" {
		return "Поле local_id обязательно для каждой прививки"
	}
	if strings.TrimSpace(v.PetLocalID) == "" {
		return "Поле pet_local_id обязательно для каждой прививки"
	}
	if msg := validateCreateVaccinationRequest(v.ToCreateVaccinationRequest()); msg != "" {
		return msg
	}
	hasNextDate := v.NextDate != nil && *v.NextDate != ""
	if v.CompletedOn != nil && *v.CompletedOn != "" {
		if !isValidDateOnly(*v.CompletedOn) {
			return "Некорректный формат completed_on, ожидается YYYY-MM-DD"
		}
		if v.CompletedAt == nil || *v.CompletedAt == "" {
			return "Поле completed_on допускается только вместе с completed_at"
		}
	}
	if v.CompletedAt != nil && *v.CompletedAt != "" {
		if _, err := time.Parse(time.RFC3339, *v.CompletedAt); err != nil {
			return "Некорректный формат completed_at, ожидается дата и время RFC 3339"
		}
		if hasNextDate {
			return "Поле completed_at не допускается вместе с next_date"
		}
	}
	if len(v.ExtraReminderPlanLocalIDs) > models.VaccinationExtraRemindersMax {
		return "Дополнительных напоминаний вакцинации не может быть больше пяти"
	}
	if len(v.ExtraReminderPlanLocalIDs) > 0 && !hasNextDate {
		return "Дополнительные напоминания вакцинации допускаются только при заданной next_date"
	}
	seen := make(map[string]bool, len(v.ExtraReminderPlanLocalIDs))
	for _, localID := range v.ExtraReminderPlanLocalIDs {
		if strings.TrimSpace(localID) == "" {
			return "Элементы extra_reminder_plan_local_ids не должны быть пустыми"
		}
		if seen[localID] {
			return "Элементы extra_reminder_plan_local_ids должны быть различными"
		}
		if v.NextReminderPlanLocalID != nil && *v.NextReminderPlanLocalID == localID {
			return "extra_reminder_plan_local_ids не должен включать next_reminder_plan_local_id"
		}
		seen[localID] = true
	}
	return ""
}

func validateImportDisease(d models.ImportDisease) string {
	if strings.TrimSpace(d.LocalID) == "" {
		return "Поле local_id обязательно для каждого заболевания"
	}
	if strings.TrimSpace(d.PetLocalID) == "" {
		return "Поле pet_local_id обязательно для каждого заболевания"
	}
	return validateCreateDiseaseRequest(d.ToCreateDiseaseRequest())
}

func validateImportVetVisit(v models.ImportVetVisit) string {
	if strings.TrimSpace(v.LocalID) == "" {
		return "Поле local_id обязательно для каждого визита к ветеринару"
	}
	if strings.TrimSpace(v.PetLocalID) == "" {
		return "Поле pet_local_id обязательно для каждого визита к ветеринару"
	}
	return validateCreateVetVisitRequest(v.ToCreateVetVisitRequest())
}

func validateImportAllergy(a models.ImportAllergy) string {
	if strings.TrimSpace(a.LocalID) == "" {
		return "Поле local_id обязательно для каждой аллергии"
	}
	if strings.TrimSpace(a.PetLocalID) == "" {
		return "Поле pet_local_id обязательно для каждой аллергии"
	}
	return validateCreateAllergyRequest(a.ToCreateAllergyRequest())
}

func validateImportMedication(m models.ImportMedication) string {
	if strings.TrimSpace(m.LocalID) == "" {
		return "Поле local_id обязательно для каждого курса лекарств"
	}
	if strings.TrimSpace(m.PetLocalID) == "" {
		return "Поле pet_local_id обязательно для каждого курса лекарств"
	}
	return validateCreateMedicationRequest(m.ToCreateMedicationRequest())
}

// validateImportReminderPlan провалидирует один элемент reminder_plans[]
// теми же правилами, что POST /reminder-plans (type, value, notes,
// расписание, tz), кроме правила «в расписании есть будущий момент»: между
// созданием локального напоминания и переносом момент мог пройти. Расписание
// при переносе не пересчитывается, поэтому потолок 60 не применяется. Ссылки
// pet_local_ids проверяются по набору питомцев запроса отдельно.
func validateImportReminderPlan(plan models.ImportReminderPlan) string {
	if strings.TrimSpace(plan.LocalID) == "" {
		return "Поле local_id обязательно для каждых настроек напоминания"
	}
	if msg := validateImportPetLocalIDs(plan.PetLocalIDs, "настроек напоминания"); msg != "" {
		return msg
	}
	if plan.Type == "" || len(plan.Value) == 0 || plan.FrequencyType == "" || plan.StartDate == "" {
		return "Обязательные поля настроек напоминания не заполнены"
	}
	if msg := validateReminderPlanData(plan.Type, plan.Value, plan.Notes); msg != "" {
		return msg
	}
	if _, ok := loadTimeZone(plan.TZ); !ok {
		return "Поле tz настроек напоминания отсутствует или некорректно"
	}
	if _, msg := parseReminderSchedule(reminderScheduleInput{
		FrequencyType: plan.FrequencyType,
		Weekdays:      plan.Weekdays,
		IntervalDays:  plan.IntervalDays,
		Times:         plan.Times,
		StartDate:     plan.StartDate,
		EndDate:       plan.EndDate,
	}); msg != "" {
		return msg
	}
	if plan.RepeatIntervalDays != nil && (*plan.RepeatIntervalDays < 1 || *plan.RepeatIntervalDays > 3) {
		return "Поле repeat_interval_days должно быть 1, 2 или 3"
	}
	if plan.Reminders == nil {
		return "Поле reminders настроек напоминания обязательно"
	}
	remindAts := make(map[int64]bool, len(plan.Reminders))
	for _, reminder := range plan.Reminders {
		if strings.TrimSpace(reminder.LocalID) == "" {
			return "Поле local_id обязательно для каждого напоминания"
		}
		remindAt, err := time.Parse(time.RFC3339, reminder.RemindAt)
		if err != nil {
			return "Некорректный формат remind_at напоминания"
		}
		if reminder.Notes != nil && len(*reminder.Notes) > maxEventFieldLen {
			return "Поле notes напоминания не должно превышать 500 символов"
		}
		if remindAts[remindAt.Unix()] {
			return "Моменты напоминаний одних настроек должны быть различны"
		}
		remindAts[remindAt.Unix()] = true
	}
	return ""
}

// ImportLocalDataHandler обрабатывает POST /import/local-data — единый
// эндпоинт разового переноса локальных данных (профиль, питомцы, события) в
// аккаунт текущего пользователя (см. "Импорт локальных данных — Backend").
func ImportLocalDataHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" || !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key обязателен и должен быть валидным UUID v4")
		return
	}

	reserved, err := database.ReserveImportIdempotencyKey(userID, idempotencyKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
		return
	}
	if !reserved {
		result, hasResult, err := database.GetImportResultByIdempotencyKey(userID, idempotencyKey)
		if err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
			return
		}
		if hasResult {
			writeJSON(w, http.StatusOK, result)
			return
		}
		// result ещё не сохранён: редкая гонка параллельных запросов с
		// одним и тем же ключом (см. CreatePetHandler) — fail open,
		// продолжаем обработку как обычный перенос.
	}

	var req models.ImportLocalDataRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}

	if req.Pets == nil || req.Events == nil || req.ReminderPlans == nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поля pets, events и reminder_plans обязательны и не должны быть null")
		return
	}

	localIDs := make(map[string]bool, len(req.Pets))
	petSpecies := make(map[string]string, len(req.Pets))
	for _, pet := range req.Pets {
		if msg := validateImportPet(pet); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if localIDs[pet.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id питомцев должно быть уникальным в пределах запроса")
			return
		}
		localIDs[pet.LocalID] = true
		petSpecies[pet.LocalID] = pet.Species
	}

	eventLocalIDs := make(map[string]bool, len(req.Events))
	for _, event := range req.Events {
		if msg := validateImportEvent(event); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		for _, petLocalID := range event.PetLocalIDs {
			if !localIDs[petLocalID] {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_ids не совпадает ни с одним local_id питомцев запроса")
				return
			}
		}
		if msg := validateEventForPets(event.Type, event.Value, importPetsForLocalIDs(event.PetLocalIDs, petSpecies)); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if eventLocalIDs[event.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id событий должно быть уникальным в пределах запроса")
			return
		}
		eventLocalIDs[event.LocalID] = true
	}

	planLocalIDs := make(map[string]models.ImportReminderPlan, len(req.ReminderPlans))
	reminderLocalIDs := make(map[string]bool)
	for _, plan := range req.ReminderPlans {
		if msg := validateImportReminderPlan(plan); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		for _, petLocalID := range plan.PetLocalIDs {
			if !localIDs[petLocalID] {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_ids настроек напоминания не совпадает ни с одним local_id питомцев запроса")
				return
			}
		}
		if msg := validateEventForPets(plan.Type, plan.Value, importPetsForLocalIDs(plan.PetLocalIDs, petSpecies)); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if _, exists := planLocalIDs[plan.LocalID]; exists {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id настроек напоминаний должно быть уникальным в пределах запроса")
			return
		}
		planLocalIDs[plan.LocalID] = plan
		for _, reminder := range plan.Reminders {
			if reminderLocalIDs[reminder.LocalID] {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id напоминаний должно быть уникальным в пределах запроса")
				return
			}
			reminderLocalIDs[reminder.LocalID] = true
		}
	}

	if req.Profile != nil {
		if msg := validateImportProfile(*req.Profile); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
	}

	// Ведпаспорт: vaccinations/diseases/vet_visits/allergies/medications —
	// опциональные массивы, каждый со своим local_id (уникальным в пределах
	// своего массива) и pet_local_id, обязанным совпадать с одним из
	// pets[].local_id этого же запроса (см. "Ведпаспорт — Backend").
	// planReferences — настройки напоминаний, на которые уже ссылается
	// прививка либо лекарство: источник настроек один.
	planReferences := make(map[string]bool, len(req.ReminderPlans))
	// nextPlanReferences — настройки, на которые ссылается
	// next_reminder_plan_local_id: только у них допустим повтор.
	nextPlanReferences := make(map[string]bool)
	vaccinationPets := make(map[string]string, len(req.Vaccinations))
	vaccinationLocalIDs := make(map[string]bool, len(req.Vaccinations))
	for _, v := range req.Vaccinations {
		if msg := validateImportVaccination(v); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if !localIDs[v.PetLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_id прививки не совпадает ни с одним local_id питомцев запроса")
			return
		}
		if vaccinationLocalIDs[v.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id прививок должно быть уникальным в пределах запроса")
			return
		}
		vaccinationLocalIDs[v.LocalID] = true
		vaccinationPets[v.LocalID] = v.PetLocalID
		if v.NextReminderPlanLocalID != nil && *v.NextReminderPlanLocalID != "" {
			nextPlanReferences[*v.NextReminderPlanLocalID] = true
		}

		// Настройки напоминания на следующую дату и дополнительных
		// напоминаний уже созданы клиентом локально: сервер переносит их как
		// есть, но источник проверяет — на настройки ссылается одна запись,
		// расписание разовое, питомец один.
		referencedPlans := make([]string, 0, 1+len(v.ExtraReminderPlanLocalIDs))
		if v.NextReminderPlanLocalID != nil && *v.NextReminderPlanLocalID != "" {
			referencedPlans = append(referencedPlans, *v.NextReminderPlanLocalID)
		}
		referencedPlans = append(referencedPlans, v.ExtraReminderPlanLocalIDs...)
		for _, planLocalID := range referencedPlans {
			plan, found := planLocalIDs[planLocalID]
			if !found {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поля next_reminder_plan_local_id и extra_reminder_plan_local_ids прививки должны совпадать с local_id настроек напоминаний запроса")
				return
			}
			if plan.FrequencyType != models.ReminderFrequencyOnce {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Настройки напоминания вакцинации должны иметь вид частоты once")
				return
			}
			if len(plan.PetLocalIDs) != 1 {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Настройки напоминания вакцинации привязываются ровно к одному питомцу")
				return
			}
			if planReferences[plan.LocalID] {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "На одни настройки напоминания не может ссылаться несколько записей")
				return
			}
			planReferences[plan.LocalID] = true
		}
		if v.AdministeredEventLocalID != nil && *v.AdministeredEventLocalID != "" && !eventLocalIDs[*v.AdministeredEventLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле administered_event_local_id прививки не совпадает ни с одним local_id событий запроса")
			return
		}
	}

	if msg := validateImportVaccinationChains(req.Vaccinations, vaccinationPets); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	for _, plan := range req.ReminderPlans {
		if plan.RepeatIntervalDays != nil && !nextPlanReferences[plan.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле repeat_interval_days допускается только у настроек, на которые ссылается next_reminder_plan_local_id вакцинации")
			return
		}
	}

	diseaseLocalIDs := make(map[string]bool, len(req.Diseases))
	for _, d := range req.Diseases {
		if msg := validateImportDisease(d); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if !localIDs[d.PetLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_id заболевания не совпадает ни с одним local_id питомцев запроса")
			return
		}
		if diseaseLocalIDs[d.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id заболеваний должно быть уникальным в пределах запроса")
			return
		}
		diseaseLocalIDs[d.LocalID] = true
	}

	vetVisitLocalIDs := make(map[string]bool, len(req.VetVisits))
	for _, v := range req.VetVisits {
		if msg := validateImportVetVisit(v); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if !localIDs[v.PetLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_id визита не совпадает ни с одним local_id питомцев запроса")
			return
		}
		if vetVisitLocalIDs[v.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id визитов должно быть уникальным в пределах запроса")
			return
		}
		vetVisitLocalIDs[v.LocalID] = true
	}

	allergyLocalIDs := make(map[string]bool, len(req.Allergies))
	for _, a := range req.Allergies {
		if msg := validateImportAllergy(a); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if !localIDs[a.PetLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_id аллергии не совпадает ни с одним local_id питомцев запроса")
			return
		}
		if allergyLocalIDs[a.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id аллергий должно быть уникальным в пределах запроса")
			return
		}
		allergyLocalIDs[a.LocalID] = true
	}

	medicationLocalIDs := make(map[string]bool, len(req.Medications))
	for _, m := range req.Medications {
		if msg := validateImportMedication(m); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		if !localIDs[m.PetLocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_local_id курса лекарств не совпадает ни с одним local_id питомцев запроса")
			return
		}
		if medicationLocalIDs[m.LocalID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле local_id курсов лекарств должно быть уникальным в пределах запроса")
			return
		}
		medicationLocalIDs[m.LocalID] = true

		if m.ReminderPlanLocalID != nil && *m.ReminderPlanLocalID != "" {
			plan, found := planLocalIDs[*m.ReminderPlanLocalID]
			if !found {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле reminder_plan_local_id лекарства не совпадает ни с одним local_id настроек напоминаний запроса")
				return
			}
			if plan.FrequencyType == models.ReminderFrequencyOnce || plan.Type != "medication" {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Настройки напоминания лекарства не могут быть разовыми и должны иметь type=medication")
				return
			}
			if len(plan.PetLocalIDs) != 1 {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Настройки напоминания лекарства привязываются ровно к одному питомцу")
				return
			}
			if planReferences[plan.LocalID] {
				writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "На одни настройки напоминания не может ссылаться несколько записей")
				return
			}
			planReferences[plan.LocalID] = true
		}
	}

	result, err := database.ImportLocalData(userID, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось выполнить перенос данных")
		return
	}

	if err := database.FinalizeImportIdempotencyKey(userID, idempotencyKey, result); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Перенос выполнен, но не удалось завершить idempotency key")
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// validateImportVaccinationChains проверяет previous_vaccination_local_id
// вакцинаций запроса: ссылка на другую вакцинацию того же питомца из этого же
// запроса, не на себя, без циклов, не более одного продолжения на вакцинацию.
// vaccinationPets — pet_local_id по local_id вакцинаций.
func validateImportVaccinationChains(vaccinations []models.ImportVaccination, vaccinationPets map[string]string) string {
	previousOf := make(map[string]string, len(vaccinations))
	successors := make(map[string]int, len(vaccinations))
	for _, v := range vaccinations {
		if v.PreviousVaccinationLocalID == nil || *v.PreviousVaccinationLocalID == "" {
			continue
		}
		previous := *v.PreviousVaccinationLocalID
		if previous == v.LocalID {
			return "Поле previous_vaccination_local_id не может ссылаться на саму вакцинацию"
		}
		previousPet, found := vaccinationPets[previous]
		if !found {
			return "Поле previous_vaccination_local_id не совпадает ни с одним local_id вакцинаций запроса"
		}
		if previousPet != v.PetLocalID {
			return "Поле previous_vaccination_local_id должно ссылаться на вакцинацию того же питомца"
		}
		successors[previous]++
		if successors[previous] > 1 {
			return "У одной вакцинации не может быть более одного продолжения"
		}
		previousOf[v.LocalID] = previous
	}
	for start := range previousOf {
		current := start
		for steps := 0; steps <= len(previousOf); steps++ {
			next, linked := previousOf[current]
			if !linked {
				break
			}
			if next == start {
				return "Связи previous_vaccination_local_id образуют цикл"
			}
			current = next
		}
	}
	return ""
}
