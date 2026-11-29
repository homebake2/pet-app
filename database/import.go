package database

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"myauthservice/models"
	"time"

	"github.com/google/uuid"
)

// ReserveImportIdempotencyKey резервирует пару (user_id, idempotency_key)
// перед началом переноса локальных данных. reserved=true — ключ использован
// этим пользователем впервые, можно продолжать перенос как обычно.
// reserved=false — ключ уже зарегистрирован, см. GetImportResultByIdempotencyKey
// для определения дальнейшего шага. Аналогично ReservePetIdempotencyKey.
func ReserveImportIdempotencyKey(userID string, idempotencyKey string) (reserved bool, err error) {
	result, err := DB.Exec(`
		INSERT INTO import_local_data_idempotency_key (user_id, idempotency_key)
		VALUES ($1, $2)
		ON CONFLICT (user_id, idempotency_key) DO NOTHING
	`, userID, idempotencyKey)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows == 1, nil
}

// GetImportResultByIdempotencyKey возвращает ранее сохранённый результат
// переноса для (user_id, idempotency_key). hasResult=false означает редкую
// гонку параллельных запросов с одним ключом (резервирование ещё не
// завершено, см. FinalizeImportIdempotencyKey) — аналогично поведению
// GetPetIDByIdempotencyKey.
func GetImportResultByIdempotencyKey(userID string, idempotencyKey string) (result models.ImportLocalDataResponse, hasResult bool, err error) {
	var petsImported, eventsImported, reminderPlansImported sql.NullInt64
	var vaccinationsImported, diseasesImported, vetVisitsImported, allergiesImported, medicationsImported sql.NullInt64
	var profileImported sql.NullBool
	var petsMapping, eventsMapping sql.NullString
	var vaccinationsMapping, diseasesMapping, vetVisitsMapping, allergiesMapping, medicationsMapping, reminderPlansMapping sql.NullString

	err = DB.QueryRow(`
		SELECT pets_imported, events_imported, profile_imported, pets_mapping, events_mapping,
		       vaccinations_imported, diseases_imported, vet_visits_imported, allergies_imported, medications_imported,
		       vaccinations_mapping, diseases_mapping, vet_visits_mapping, allergies_mapping, medications_mapping,
		       reminder_plans_imported, reminder_plans_mapping
		FROM import_local_data_idempotency_key
		WHERE user_id = $1 AND idempotency_key = $2
	`, userID, idempotencyKey).Scan(
		&petsImported, &eventsImported, &profileImported, &petsMapping, &eventsMapping,
		&vaccinationsImported, &diseasesImported, &vetVisitsImported, &allergiesImported, &medicationsImported,
		&vaccinationsMapping, &diseasesMapping, &vetVisitsMapping, &allergiesMapping, &medicationsMapping,
		&reminderPlansImported, &reminderPlansMapping,
	)
	if err != nil {
		return models.ImportLocalDataResponse{}, false, err
	}

	if !petsImported.Valid {
		return models.ImportLocalDataResponse{}, false, nil
	}

	pets := []models.ImportedPet{}
	if petsMapping.Valid {
		if err = json.Unmarshal([]byte(petsMapping.String), &pets); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}

	events := []models.ImportedEvent{}
	if eventsMapping.Valid {
		if err = json.Unmarshal([]byte(eventsMapping.String), &events); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}

	vaccinations := []models.ImportedVaccination{}
	if vaccinationsMapping.Valid {
		if err = json.Unmarshal([]byte(vaccinationsMapping.String), &vaccinations); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}
	diseases := []models.ImportedDisease{}
	if diseasesMapping.Valid {
		if err = json.Unmarshal([]byte(diseasesMapping.String), &diseases); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}
	vetVisits := []models.ImportedVetVisit{}
	if vetVisitsMapping.Valid {
		if err = json.Unmarshal([]byte(vetVisitsMapping.String), &vetVisits); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}
	allergies := []models.ImportedAllergy{}
	if allergiesMapping.Valid {
		if err = json.Unmarshal([]byte(allergiesMapping.String), &allergies); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}
	medications := []models.ImportedMedication{}
	if medicationsMapping.Valid {
		if err = json.Unmarshal([]byte(medicationsMapping.String), &medications); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}

	reminderPlans := []models.ImportedReminderPlan{}
	if reminderPlansMapping.Valid {
		if err = json.Unmarshal([]byte(reminderPlansMapping.String), &reminderPlans); err != nil {
			return models.ImportLocalDataResponse{}, false, err
		}
	}

	return models.ImportLocalDataResponse{
		PetsImported:         int(petsImported.Int64),
		EventsImported:       int(eventsImported.Int64),
		ProfileImported:      profileImported.Bool,
		Pets:                 pets,
		Events:               events,
		VaccinationsImported: int(vaccinationsImported.Int64),
		DiseasesImported:     int(diseasesImported.Int64),
		VetVisitsImported:    int(vetVisitsImported.Int64),
		AllergiesImported:    int(allergiesImported.Int64),
		MedicationsImported:  int(medicationsImported.Int64),
		Vaccinations:         vaccinations,
		Diseases:             diseases,
		VetVisits:            vetVisits,
		Allergies:            allergies,
		Medications:          medications,

		ReminderPlansImported: int(reminderPlansImported.Int64),
		ReminderPlans:         reminderPlans,
	}, true, nil
}

// FinalizeImportIdempotencyKey связывает ранее зарезервированный ключ с
// результатом успешно завершённого переноса.
func FinalizeImportIdempotencyKey(userID string, idempotencyKey string, result models.ImportLocalDataResponse) error {
	petsMapping, err := json.Marshal(result.Pets)
	if err != nil {
		return err
	}
	eventsMapping, err := json.Marshal(result.Events)
	if err != nil {
		return err
	}
	vaccinationsMapping, err := json.Marshal(result.Vaccinations)
	if err != nil {
		return err
	}
	diseasesMapping, err := json.Marshal(result.Diseases)
	if err != nil {
		return err
	}
	vetVisitsMapping, err := json.Marshal(result.VetVisits)
	if err != nil {
		return err
	}
	allergiesMapping, err := json.Marshal(result.Allergies)
	if err != nil {
		return err
	}
	medicationsMapping, err := json.Marshal(result.Medications)
	if err != nil {
		return err
	}
	reminderPlansMapping, err := json.Marshal(result.ReminderPlans)
	if err != nil {
		return err
	}
	_, err = DB.Exec(`
		UPDATE import_local_data_idempotency_key
		SET pets_imported = $1, events_imported = $2, profile_imported = $3, pets_mapping = $4, events_mapping = $5,
		    vaccinations_imported = $6, diseases_imported = $7, vet_visits_imported = $8, allergies_imported = $9, medications_imported = $10,
		    vaccinations_mapping = $11, diseases_mapping = $12, vet_visits_mapping = $13, allergies_mapping = $14, medications_mapping = $15,
		    reminder_plans_imported = $16, reminder_plans_mapping = $17
		WHERE user_id = $18 AND idempotency_key = $19
	`, result.PetsImported, result.EventsImported, result.ProfileImported, string(petsMapping), string(eventsMapping),
		result.VaccinationsImported, result.DiseasesImported, result.VetVisitsImported, result.AllergiesImported, result.MedicationsImported,
		string(vaccinationsMapping), string(diseasesMapping), string(vetVisitsMapping), string(allergiesMapping), string(medicationsMapping),
		result.ReminderPlansImported, string(reminderPlansMapping),
		userID, idempotencyKey)
	return err
}

// ImportLocalData атомарно переносит питомцев, события и (опционально)
// профиль из тела запроса POST /import/local-data в аккаунт userID: одна
// транзакция БД охватывает все вставки — либо создаются все перечисленные
// записи, либо (при любой ошибке) ни одна (см. "Импорт локальных данных —
// Backend", разделы 3 и 4). Сервер всегда выдаёт новые id; local_id/
// pet_local_id используются только для сопоставления питомец↔событие внутри
// этого вызова и нигде не сохраняются.
func ImportLocalData(userID string, req models.ImportLocalDataRequest) (result models.ImportLocalDataResponse, err error) {
	tx, err := DB.Begin()
	if err != nil {
		return result, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	localIDToServerID := make(map[string]uuid.UUID, len(req.Pets))
	for _, pet := range req.Pets {
		var petID uuid.UUID
		petID, err = insertPetWith(tx, userID, pet.ToCreatePetRequest())
		if err != nil {
			return result, err
		}
		localIDToServerID[pet.LocalID] = petID
	}

	eventInserts := make([]EventInsert, len(req.Events))
	for i, event := range req.Events {
		var petIDs []uuid.UUID
		petIDs, err = resolveImportedPetIDs(localIDToServerID, event.PetLocalIDs, "event")
		if err != nil {
			return result, err
		}
		eventInserts[i] = EventInsert{PetIDs: petIDs, Fields: event.Fields()}
	}
	var eventIDs []uuid.UUID
	eventIDs, err = InsertEventsWith(tx, userID, eventInserts)
	if err != nil {
		return result, err
	}
	eventLocalIDToServerID := make(map[string]uuid.UUID, len(req.Events))
	for i, event := range req.Events {
		eventLocalIDToServerID[event.LocalID] = eventIDs[i]
	}

	// Настройки напоминаний переносятся ровно с теми напоминаниями, что
	// присланы: расписание на сервере не пересчитывается. Источник настроек
	// записывается ниже, когда вставлены лекарства и прививки, которые на них
	// ссылаются; до этого все настройки — manual.
	planLocalIDToServerID := make(map[string]uuid.UUID, len(req.ReminderPlans))
	importedReminderPlans := make([]models.ImportedReminderPlan, 0, len(req.ReminderPlans))
	for _, plan := range req.ReminderPlans {
		var petIDs []uuid.UUID
		petIDs, err = resolveImportedPetIDs(localIDToServerID, plan.PetLocalIDs, "reminder_plan")
		if err != nil {
			return result, err
		}
		var planID uuid.UUID
		var reminderIDs []uuid.UUID
		planID, reminderIDs, err = insertImportedReminderPlan(tx, userID, petIDs, plan)
		if err != nil {
			return result, err
		}
		planLocalIDToServerID[plan.LocalID] = planID
		imported := models.ImportedReminderPlan{LocalID: plan.LocalID, ID: planID.String(), Reminders: make([]models.ImportedReminder, 0, len(plan.Reminders))}
		for i, reminder := range plan.Reminders {
			imported.Reminders = append(imported.Reminders, models.ImportedReminder{LocalID: reminder.LocalID, ID: reminderIDs[i].String()})
		}
		importedReminderPlans = append(importedReminderPlans, imported)
	}

	profileImported := false
	if req.Profile != nil {
		if err = UpsertProfileWith(tx, userID, req.Profile.ToProfile(userID)); err != nil {
			return result, err
		}
		profileImported = true
	}

	// Ведпаспорт: vaccinations/diseases/vet_visits/allergies/medications —
	// та же схема, что и pets/events выше (local_id -> серверный id); ссылки
	// между записями разрешаются по этим отображениям в той же транзакции.
	vaccinationLocalIDToServerID := make(map[string]uuid.UUID, len(req.Vaccinations))
	batchIDs := make(map[string]uuid.UUID)
	for _, v := range req.Vaccinations {
		petID, ok := localIDToServerID[v.PetLocalID]
		if !ok {
			err = fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (vaccination)", v.PetLocalID)
			return result, err
		}
		administeredEventID, lookupErr := importVaccinationEventID(v.AdministeredEventLocalID, eventLocalIDToServerID)
		if lookupErr != nil {
			err = lookupErr
			return result, err
		}
		var reminderPlanID uuid.NullUUID
		if v.ReminderPlanLocalID != nil && *v.ReminderPlanLocalID != "" {
			serverID, found := planLocalIDToServerID[*v.ReminderPlanLocalID]
			if !found {
				err = fmt.Errorf("import: reminder_plan_local_id %q не найден среди перенесённых настроек напоминаний (vaccination)", *v.ReminderPlanLocalID)
				return result, err
			}
			reminderPlanID = uuid.NullUUID{UUID: serverID, Valid: true}
		}
		var insert VaccinationInsert
		insert, err = VaccinationInsertFromRequest(petID, userID, v.ToCreateVaccinationRequest())
		if err != nil {
			return result, err
		}
		insert.AdministeredEventID = administeredEventID
		insert.ReminderPlanID = reminderPlanID
		if v.BatchID != nil && *v.BatchID != "" {
			serverBatch, found := batchIDs[*v.BatchID]
			if !found {
				serverBatch = uuid.New()
				batchIDs[*v.BatchID] = serverBatch
			}
			insert.BatchID = uuid.NullUUID{UUID: serverBatch, Valid: true}
		}
		if v.ReminderSnapshot != nil {
			insert.ReminderSnapshot, err = json.Marshal(v.ReminderSnapshot)
			if err != nil {
				return result, err
			}
		}
		var vaccinationID uuid.UUID
		vaccinationID, err = InsertVaccinationWith(tx, insert)
		if err != nil {
			return result, err
		}
		if reminderPlanID.Valid {
			err = SetReminderPlanSourceWith(tx, reminderPlanID.UUID, models.ReminderSourceVaccination, uuid.NullUUID{UUID: vaccinationID, Valid: true})
			if err != nil {
				return result, err
			}
		}
		// Настройки дополнительных напоминаний уже созданы клиентом локально:
		// им записывается источник (source = vaccination_extra, source_id = id
		// прививки); расписание сервер не пересчитывает.
		for _, extraLocalID := range v.ExtraReminderPlanLocalIDs {
			serverID, found := planLocalIDToServerID[extraLocalID]
			if !found {
				err = fmt.Errorf("import: extra_reminder_plan_local_ids %q не найден среди перенесённых настроек напоминаний (vaccination)", extraLocalID)
				return result, err
			}
			err = SetReminderPlanSourceWith(tx, serverID, models.ReminderSourceVaccinationExtra, uuid.NullUUID{UUID: vaccinationID, Valid: true})
			if err != nil {
				return result, err
			}
		}
		vaccinationLocalIDToServerID[v.LocalID] = vaccinationID
	}

	// Связи «продолжение → предыдущая» разрешаются после вставки всех
	// вакцинаций: переносится состояние как есть.
	for _, v := range req.Vaccinations {
		if v.PreviousVaccinationLocalID == nil || *v.PreviousVaccinationLocalID == "" {
			continue
		}
		previousID, found := vaccinationLocalIDToServerID[*v.PreviousVaccinationLocalID]
		if !found {
			err = fmt.Errorf("import: previous_vaccination_local_id %q не найден среди перенесённых вакцинаций", *v.PreviousVaccinationLocalID)
			return result, err
		}
		previous := uuid.NullUUID{UUID: previousID, Valid: true}
		if err = UpdateVaccinationWith(tx, vaccinationLocalIDToServerID[v.LocalID], VaccinationUpdate{PreviousID: &previous}); err != nil {
			return result, err
		}
	}

	diseaseLocalIDToServerID := make(map[string]uuid.UUID, len(req.Diseases))
	for _, d := range req.Diseases {
		petID, ok := localIDToServerID[d.PetLocalID]
		if !ok {
			err = fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (disease)", d.PetLocalID)
			return result, err
		}
		var diseaseID uuid.UUID
		diseaseID, err = importDiseaseWith(tx, petID, userID, d)
		if err != nil {
			return result, err
		}
		diseaseLocalIDToServerID[d.LocalID] = diseaseID
	}

	// Аллергии вставляются раньше визитов и лекарств, которые на них
	// ссылаются.
	allergyLocalIDToServerID := make(map[string]uuid.UUID, len(req.Allergies))
	for _, a := range req.Allergies {
		petID, ok := localIDToServerID[a.PetLocalID]
		if !ok {
			err = fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (allergy)", a.PetLocalID)
			return result, err
		}
		var allergyID uuid.UUID
		allergyID, err = insertAllergyWith(tx, petID, userID, a.ToCreateAllergyRequest(), "")
		if err != nil {
			return result, err
		}
		allergyLocalIDToServerID[a.LocalID] = allergyID
	}

	vetVisitLocalIDToServerID := make(map[string]uuid.UUID, len(req.VetVisits))
	for _, v := range req.VetVisits {
		petID, ok := localIDToServerID[v.PetLocalID]
		if !ok {
			err = fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (vet_visit)", v.PetLocalID)
			return result, err
		}
		var vetVisitID uuid.UUID
		vetVisitID, err = importVetVisitWith(tx, petID, userID, v, eventLocalIDToServerID, planLocalIDToServerID, diseaseLocalIDToServerID, allergyLocalIDToServerID)
		if err != nil {
			return result, err
		}
		vetVisitLocalIDToServerID[v.LocalID] = vetVisitID
	}
	// Ссылки на предыдущий визит разрешаются после вставки всех визитов.
	for _, v := range req.VetVisits {
		if v.PreviousVisitLocalID == nil || *v.PreviousVisitLocalID == "" {
			continue
		}
		var previousID uuid.UUID
		previousID, err = resolveImportedID(vetVisitLocalIDToServerID, *v.PreviousVisitLocalID, "previous_visit_local_id")
		if err != nil {
			return result, err
		}
		if err = SetVetVisitPreviousWith(tx, vetVisitLocalIDToServerID[v.LocalID], previousID); err != nil {
			return result, err
		}
	}

	medicationLocalIDToServerID := make(map[string]uuid.UUID, len(req.Medications))
	for _, m := range req.Medications {
		petID, ok := localIDToServerID[m.PetLocalID]
		if !ok {
			err = fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (medication)", m.PetLocalID)
			return result, err
		}
		var medicationID uuid.UUID
		medicationID, err = importMedicationWith(tx, petID, userID, m, planLocalIDToServerID, diseaseLocalIDToServerID, allergyLocalIDToServerID, vetVisitLocalIDToServerID)
		if err != nil {
			return result, err
		}
		medicationLocalIDToServerID[m.LocalID] = medicationID
	}

	// Ссылки событий на лекарства записываются после вставки лекарств.
	var linkedEventIDs, linkedMedicationIDs []uuid.UUID
	for _, event := range req.Events {
		if event.MedicationLocalID == nil || *event.MedicationLocalID == "" {
			continue
		}
		var medicationID uuid.UUID
		medicationID, err = resolveImportedID(medicationLocalIDToServerID, *event.MedicationLocalID, "medication_local_id")
		if err != nil {
			return result, err
		}
		linkedEventIDs = append(linkedEventIDs, eventLocalIDToServerID[event.LocalID])
		linkedMedicationIDs = append(linkedMedicationIDs, medicationID)
	}
	if err = SetEventsMedicationWith(tx, linkedEventIDs, linkedMedicationIDs); err != nil {
		return result, err
	}

	if err = tx.Commit(); err != nil {
		return result, err
	}

	importedPets := make([]models.ImportedPet, 0, len(req.Pets))
	for _, pet := range req.Pets {
		importedPets = append(importedPets, models.ImportedPet{
			LocalID: pet.LocalID,
			ID:      localIDToServerID[pet.LocalID].String(),
		})
	}

	importedEvents := make([]models.ImportedEvent, 0, len(req.Events))
	for _, event := range req.Events {
		importedEvents = append(importedEvents, models.ImportedEvent{
			LocalID: event.LocalID,
			ID:      eventLocalIDToServerID[event.LocalID].String(),
		})
	}

	importedVaccinations := make([]models.ImportedVaccination, 0, len(req.Vaccinations))
	for _, v := range req.Vaccinations {
		importedVaccinations = append(importedVaccinations, models.ImportedVaccination{
			LocalID: v.LocalID,
			ID:      vaccinationLocalIDToServerID[v.LocalID].String(),
		})
	}
	importedDiseases := make([]models.ImportedDisease, 0, len(req.Diseases))
	for _, d := range req.Diseases {
		importedDiseases = append(importedDiseases, models.ImportedDisease{
			LocalID: d.LocalID,
			ID:      diseaseLocalIDToServerID[d.LocalID].String(),
		})
	}
	importedVetVisits := make([]models.ImportedVetVisit, 0, len(req.VetVisits))
	for _, v := range req.VetVisits {
		importedVetVisits = append(importedVetVisits, models.ImportedVetVisit{
			LocalID: v.LocalID,
			ID:      vetVisitLocalIDToServerID[v.LocalID].String(),
		})
	}
	importedAllergies := make([]models.ImportedAllergy, 0, len(req.Allergies))
	for _, a := range req.Allergies {
		importedAllergies = append(importedAllergies, models.ImportedAllergy{
			LocalID: a.LocalID,
			ID:      allergyLocalIDToServerID[a.LocalID].String(),
		})
	}
	importedMedications := make([]models.ImportedMedication, 0, len(req.Medications))
	for _, m := range req.Medications {
		importedMedications = append(importedMedications, models.ImportedMedication{
			LocalID: m.LocalID,
			ID:      medicationLocalIDToServerID[m.LocalID].String(),
		})
	}

	result = models.ImportLocalDataResponse{
		PetsImported:         len(req.Pets),
		EventsImported:       len(req.Events),
		ProfileImported:      profileImported,
		Pets:                 importedPets,
		Events:               importedEvents,
		VaccinationsImported: len(req.Vaccinations),
		DiseasesImported:     len(req.Diseases),
		VetVisitsImported:    len(req.VetVisits),
		AllergiesImported:    len(req.Allergies),
		MedicationsImported:  len(req.Medications),
		Vaccinations:         importedVaccinations,
		Diseases:             importedDiseases,
		VetVisits:            importedVetVisits,
		Allergies:            importedAllergies,
		Medications:          importedMedications,

		ReminderPlansImported: len(req.ReminderPlans),
		ReminderPlans:         importedReminderPlans,
	}
	return result, nil
}

// derefOrEmpty возвращает *s, либо "" если s == nil — используется для
// передачи опциональных дат в importVaccinationEventID без дополнительного
// ветвления в вызывающем коде.
func derefOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// importVaccinationEventID определяет administered_event_id импортируемой
// прививки: факт на дату введения уже перенесён в этом же запросе
// (events[]), достаточно найти его серверный id по
// administered_event_local_id. Если ссылки нет (факт удалён на устройстве),
// у прививки остаётся пустая ссылка — новый факт при переносе не создаётся.
func importVaccinationEventID(eventLocalID *string, eventLocalIDToServerID map[string]uuid.UUID) (uuid.NullUUID, error) {
	if eventLocalID == nil || *eventLocalID == "" {
		return uuid.NullUUID{}, nil
	}
	serverID, ok := eventLocalIDToServerID[*eventLocalID]
	if !ok {
		return uuid.NullUUID{}, fmt.Errorf("import: event_local_id %q не найден среди перенесённых событий (vaccination)", *eventLocalID)
	}
	return uuid.NullUUID{UUID: serverID, Valid: true}, nil
}

// resolveImportedPetIDs разрешает ссылки pet_local_ids элемента запроса в
// серверные id перенесённых питомцев, сохраняя порядок. owner — вид элемента
// для сообщения об ошибке.
func resolveImportedPetIDs(localIDToServerID map[string]uuid.UUID, localIDs []string, owner string) ([]uuid.UUID, error) {
	petIDs := make([]uuid.UUID, 0, len(localIDs))
	for _, localID := range localIDs {
		petID, ok := localIDToServerID[localID]
		if !ok {
			// Не должно происходить: pet_local_ids уже провалидированы
			// хендлером перед вызовом ImportLocalData. Защитная проверка на
			// случай рассинхрона между валидацией и этой функцией.
			return nil, fmt.Errorf("import: pet_local_id %q не найден среди перенесённых питомцев (%s)", localID, owner)
		}
		petIDs = append(petIDs, petID)
	}
	return petIDs, nil
}

// insertImportedReminderPlan вставляет перенесённые настройки напоминания
// (источник manual — реальный источник записывается после вставки лекарств и
// прививок) и по одной строке reminder на каждое присланное напоминание.
// Расписание не пересчитывается. Возвращает id настроек и id напоминаний в
// порядке plan.Reminders.
func insertImportedReminderPlan(exec dbExecutor, userID string, petIDs []uuid.UUID, plan models.ImportReminderPlan) (uuid.UUID, []uuid.UUID, error) {
	ownerID, err := uuid.Parse(userID)
	if err != nil {
		return uuid.Nil, nil, err
	}
	startDate, err := time.Parse("2006-01-02", plan.StartDate)
	if err != nil {
		return uuid.Nil, nil, err
	}
	var endDate sql.NullTime
	if plan.EndDate != nil && *plan.EndDate != "" {
		t, err := time.Parse("2006-01-02", *plan.EndDate)
		if err != nil {
			return uuid.Nil, nil, err
		}
		endDate = sql.NullTime{Time: t, Valid: true}
	}
	var intervalDays sql.NullInt64
	if plan.IntervalDays != nil {
		intervalDays = sql.NullInt64{Int64: int64(*plan.IntervalDays), Valid: true}
	}
	var notes sql.NullString
	if plan.Notes != nil && *plan.Notes != "" {
		notes = sql.NullString{String: *plan.Notes, Valid: true}
	}
	planID := uuid.New()
	planRow := models.ReminderPlanDB{
		ID:            planID,
		UserID:        ownerID,
		Source:        models.ReminderSourceManual,
		Type:          plan.Type,
		Value:         plan.Value,
		Notes:         notes,
		FrequencyType: plan.FrequencyType,
		Weekdays:      plan.Weekdays,
		IntervalDays:  intervalDays,
		Times:         plan.Times,
		StartDate:     startDate,
		EndDate:       endDate,
		TZ:            plan.TZ,
	}
	if plan.RepeatIntervalDays != nil {
		planRow.RepeatIntervalDays = sql.NullInt64{Int64: int64(*plan.RepeatIntervalDays), Valid: true}
	}
	moments := make([]models.ReminderMoment, 0, len(plan.Reminders))
	for _, reminder := range plan.Reminders {
		remindAt, err := time.Parse(time.RFC3339, reminder.RemindAt)
		if err != nil {
			return uuid.Nil, nil, err
		}
		moments = append(moments, models.ReminderMoment{RemindAt: remindAt, Notes: reminder.Notes})
	}
	// Вставка строки настроек без напоминаний, затем напоминаний — чтобы
	// получить их id в порядке запроса.
	if err := InsertReminderPlanWith(exec, planRow, petIDs, nil); err != nil {
		return uuid.Nil, nil, err
	}
	reminderIDs, err := InsertRemindersWith(exec, planID, moments)
	if err != nil {
		return uuid.Nil, nil, err
	}
	return planID, reminderIDs, nil
}

// resolveImportedID разрешает ссылку *_local_id на элемент того же запроса.
// Ссылки уже проверены обработчиком; ошибка здесь — рассинхрон проверки и
// вставки.
func resolveImportedID(ids map[string]uuid.UUID, localID, field string) (uuid.UUID, error) {
	id, ok := ids[localID]
	if !ok {
		return uuid.Nil, fmt.Errorf("import: %s %q не найден среди перенесённых записей", field, localID)
	}
	return id, nil
}

func resolveImportedIDs(ids map[string]uuid.UUID, localIDs []string, field string) ([]uuid.UUID, error) {
	result := make([]uuid.UUID, 0, len(localIDs))
	for _, localID := range localIDs {
		id, err := resolveImportedID(ids, localID, field)
		if err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, nil
}

// importDiseaseWith вставляет заболевание вместе с историей состояний; без
// присланной истории записывается текущее состояние с даты диагноза.
func importDiseaseWith(tx dbExecutor, petID uuid.UUID, userID string, d models.ImportDisease) (uuid.UUID, error) {
	insert, err := DiseaseInsertFromRequest(petID, userID, d.ToCreateDiseaseRequest())
	if err != nil {
		return uuid.Nil, err
	}
	id, err := InsertDiseaseWith(tx, insert)
	if err != nil {
		return uuid.Nil, err
	}
	history := d.History
	if len(history) == 0 {
		history = []models.DiseaseStateChange{{Status: d.Status, Date: d.DiagnosedDate}}
	}
	for _, change := range history {
		date, err := time.Parse("2006-01-02", change.Date)
		if err != nil {
			return uuid.Nil, err
		}
		if err := AddDiseaseStateWith(tx, id, change.Status, date); err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// importVetVisitWith вставляет визит с его состоянием, фактом, связями и
// настройками напоминаний.
func importVetVisitWith(tx dbExecutor, petID uuid.UUID, userID string, v models.ImportVetVisit, eventIDs, planIDs, diseaseIDs, allergyIDs map[string]uuid.UUID) (uuid.UUID, error) {
	insert, err := VetVisitInsertFromRequest(petID, userID, v.ToCreateVetVisitRequest())
	if err != nil {
		return uuid.Nil, err
	}
	if v.CompletedAt != nil && *v.CompletedAt != "" {
		completedAt, err := time.Parse(time.RFC3339, *v.CompletedAt)
		if err != nil {
			return uuid.Nil, err
		}
		insert.CompletedAt = sql.NullTime{Time: completedAt.UTC(), Valid: true}
	}
	if v.EventLocalID != nil && *v.EventLocalID != "" {
		eventID, err := resolveImportedID(eventIDs, *v.EventLocalID, "event_local_id")
		if err != nil {
			return uuid.Nil, err
		}
		insert.EventID = uuid.NullUUID{UUID: eventID, Valid: true}
	}
	id, err := InsertVetVisitWith(tx, insert)
	if err != nil {
		return uuid.Nil, err
	}
	diseases, err := resolveImportedIDs(diseaseIDs, v.DiseaseLocalIDs, "disease_local_ids")
	if err != nil {
		return uuid.Nil, err
	}
	if err := VetVisitDiseaseLinks.InsertWith(tx, id, diseases); err != nil {
		return uuid.Nil, err
	}
	allergies, err := resolveImportedIDs(allergyIDs, v.AllergyLocalIDs, "allergy_local_ids")
	if err != nil {
		return uuid.Nil, err
	}
	if err := VetVisitAllergyLinks.InsertWith(tx, id, allergies); err != nil {
		return uuid.Nil, err
	}
	plans, err := resolveImportedIDs(planIDs, v.ReminderPlanLocalIDs, "reminder_plan_local_ids")
	if err != nil {
		return uuid.Nil, err
	}
	for _, planID := range plans {
		if err := SetReminderPlanSourceWith(tx, planID, models.ReminderSourceVetVisit, uuid.NullUUID{UUID: id, Valid: true}); err != nil {
			return uuid.Nil, err
		}
	}
	return id, nil
}

// importMedicationWith вставляет лекарство с его связями; набор напоминаний
// переносится как есть, расписание не пересчитывается.
func importMedicationWith(tx dbExecutor, petID uuid.UUID, userID string, m models.ImportMedication, planIDs, diseaseIDs, allergyIDs, vetVisitIDs map[string]uuid.UUID) (uuid.UUID, error) {
	asNeeded := m.AsNeeded != nil && *m.AsNeeded
	startDate, err := nullableDate(m.StartDate)
	if err != nil {
		return uuid.Nil, err
	}
	endDate, err := nullableDate(m.EndDate)
	if err != nil {
		return uuid.Nil, err
	}
	finishedOn, err := nullableDate(m.FinishedOn)
	if err != nil {
		return uuid.Nil, err
	}
	insert := MedicationInsert{
		PetID:  petID,
		UserID: userID,
		Name:   m.Name,
		Dosage: m.Dosage,
		MedicationSchedule: models.MedicationSchedule{
			AsNeeded:  asNeeded,
			StartDate: startDate,
			EndDate:   endDate,
			Stages:    m.Stages,
		},
		FinishedOn:       finishedOn,
		RemindersEnabled: !asNeeded && m.RemindersEnabled != nil && *m.RemindersEnabled,
		Note:             nullableText(m.Note),
	}
	if m.VetVisitLocalID != nil && *m.VetVisitLocalID != "" {
		visitID, err := resolveImportedID(vetVisitIDs, *m.VetVisitLocalID, "vet_visit_local_id")
		if err != nil {
			return uuid.Nil, err
		}
		insert.VetVisitID = uuid.NullUUID{UUID: visitID, Valid: true}
	}
	id, err := InsertMedicationWith(tx, insert)
	if err != nil {
		return uuid.Nil, err
	}
	diseases, err := resolveImportedIDs(diseaseIDs, m.DiseaseLocalIDs, "disease_local_ids")
	if err != nil {
		return uuid.Nil, err
	}
	if err := MedicationDiseaseLinks.InsertWith(tx, id, diseases); err != nil {
		return uuid.Nil, err
	}
	allergies, err := resolveImportedIDs(allergyIDs, m.AllergyLocalIDs, "allergy_local_ids")
	if err != nil {
		return uuid.Nil, err
	}
	if err := MedicationAllergyLinks.InsertWith(tx, id, allergies); err != nil {
		return uuid.Nil, err
	}
	if m.ReminderPlanLocalID == nil || *m.ReminderPlanLocalID == "" {
		return id, nil
	}
	planID, err := resolveImportedID(planIDs, *m.ReminderPlanLocalID, "reminder_plan_local_id")
	if err != nil {
		return uuid.Nil, err
	}
	if err := SetMedicationReminderPlanIDWith(tx, id, uuid.NullUUID{UUID: planID, Valid: true}); err != nil {
		return uuid.Nil, err
	}
	return id, SetReminderPlanSourceWith(tx, planID, models.ReminderSourceMedication, uuid.NullUUID{UUID: id, Valid: true})
}
