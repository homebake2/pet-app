// Лекарства: список, чтение, создание, редактирование, набор напоминаний,
// завершение и возобновление приёма, удаление.
package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

const medicationNotFoundMessage = "Курс лекарств не найден"

// validateCreateMedicationRequest проверяет поля лекарства и возвращает
// разобранную схему приёма; общая часть создания и переноса локальных данных.
// Связи проверяются отдельно.
func validateCreateMedicationRequest(req models.CreateMedicationRequest) (models.MedicationSchedule, string) {
	if !isRequiredText(req.Name, models.MedicationNameMaxLen) {
		return models.MedicationSchedule{}, "Некорректное значение name"
	}
	if !isRequiredText(req.Dosage, models.MedicationDosageMaxLen) {
		return models.MedicationSchedule{}, "Некорректное значение dosage"
	}
	if req.AsNeeded == nil {
		return models.MedicationSchedule{}, "Поле as_needed обязательно"
	}
	schedule, msg := parseMedicationSchedule(*req.AsNeeded, req.StartDate, req.EndDate, req.Stages)
	if msg != "" {
		return schedule, msg
	}
	if schedule.AsNeeded && req.AddReminders != nil && *req.AddReminders {
		return schedule, "Поле add_reminders недопустимо при as_needed=true"
	}
	if exceedsLen(req.Note, models.MedicationNoteMaxLen) {
		return schedule, "Поле note превышает допустимую длину"
	}
	return schedule, ""
}

// ---------------------------------------------------------------------------
// Ответы.
// ---------------------------------------------------------------------------

// medicationAddableReminders — моменты, которые можно добавить в набор сейчас:
// ближайшие моменты расписания позже и текущего момента, и самого позднего
// созданного напоминания, в пределах потолка набора. Без набора stats нулевое.
func medicationAddableReminders(m models.MedicationDB, stats database.ReminderSetStats, loc *time.Location, now time.Time) []models.ReminderMoment {
	if medicationIsCompleted(m, loc, now) {
		return nil
	}
	after := now
	if stats.Latest.After(after) {
		after = stats.Latest
	}
	return medicationMoments(m.MedicationSchedule, loc, after, nil, models.ReminderMaxMomentsPerOperation-stats.Remaining)
}

// medicationResponses строит ответы лекарств одного питомца: вычисляемые поля
// (в поясе loc), связи, состояние набора напоминаний, последний приём, число
// файлов и автора. Порядок ответов — порядок items.
func medicationResponses(userID string, petID uuid.UUID, items []models.MedicationDB, loc *time.Location, now time.Time) ([]models.MedicationResponse, error) {
	ids := make([]uuid.UUID, len(items))
	var planIDs []uuid.UUID
	for i, m := range items {
		ids[i] = m.ID
		if m.ReminderPlanID.Valid {
			planIDs = append(planIDs, m.ReminderPlanID.UUID)
		}
	}
	filesCounts, err := database.CountFilesForOwners(medicationFileOwnerType, ids)
	if err != nil {
		return nil, err
	}
	authors, err := vetPassportAuthors(userID, database.MedicationTable, petID, ids)
	if err != nil {
		return nil, err
	}
	links, err := database.MedicationDiseaseLinks.VisibleWith(database.DB, ids)
	if err != nil {
		return nil, err
	}
	allergies, err := database.MedicationAllergyLinks.VisibleWith(database.DB, ids)
	if err != nil {
		return nil, err
	}
	stats, err := database.GetReminderSetStatsWith(database.DB, planIDs, now)
	if err != nil {
		return nil, err
	}
	marked, err := database.ListMarkedRemindMomentsWith(database.DB, planIDs, now)
	if err != nil {
		return nil, err
	}
	local := now.In(loc)
	dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	intakes, err := database.GetIntakeStats(ids, dayStart, dayStart.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}

	responses := make([]models.MedicationResponse, 0, len(items))
	for _, m := range items {
		completed := medicationIsCompleted(m, loc, now)
		var set database.ReminderSetStats
		if m.ReminderPlanID.Valid {
			set = stats[m.ReminderPlanID.UUID]
		}
		resp := models.MedicationResponse{
			ID:             m.ID.String(),
			PetID:          m.PetID.String(),
			Name:           m.Name,
			Dosage:         m.Dosage,
			AsNeeded:       m.AsNeeded,
			StartDate:      nullTimeToDateStrPtr(m.StartDate),
			EndDate:        nullTimeToDateStrPtr(m.EndDate),
			Stages:         m.Stages,
			FinishedOn:     nullTimeToDateStrPtr(m.FinishedOn),
			IsCompleted:    completed,
			ReminderPlanID: nullUUIDString(m.ReminderPlanID),
			Reminders: models.MedicationReminders{
				Enabled:   m.RemindersEnabled && !completed,
				Remaining: set.Remaining,
				CanAdd:    len(medicationAddableReminders(m, set, loc, now)),
			},
			DiseaseIDs: uuidStrings(links[m.ID]),
			AllergyIDs: uuidStrings(allergies[m.ID]),
			VetVisitID: nullUUIDString(m.VetVisitID),
			FilesCount: filesCounts[m.ID],
			CreatedAt:  m.CreatedAt.UTC().Format(time.RFC3339),
			Author:     authors[m.ID],
		}
		if next := medicationNextDose(m, loc, now, marked[m.ReminderPlanID.UUID]); next != nil {
			s := next.UTC().Format(time.RFC3339)
			resp.NextDose = &s
		}
		if intake, ok := intakes[m.ID]; ok {
			resp.TodayIntakesCount = intake.InDay
			s := intake.Last.UTC().Format(time.RFC3339)
			resp.LastIntakeAt = &s
		}
		if m.Note.Valid {
			resp.Note = &m.Note.String
		}
		responses = append(responses, resp)
	}
	return responses, nil
}

// medicationListLess — порядок списка: незавершённые по ближайшему приёму
// (без него — после них), затем завершённые по дате окончания по убыванию.
// При равенстве — более новые записи раньше.
func medicationListLess(a, b models.MedicationResponse, aCreated, bCreated time.Time) bool {
	if a.IsCompleted != b.IsCompleted {
		return !a.IsCompleted
	}
	if a.IsCompleted {
		ad, bd := medicationEndedOn(a), medicationEndedOn(b)
		if ad != bd {
			return ad > bd
		}
		return aCreated.After(bCreated)
	}
	if (a.NextDose == nil) != (b.NextDose == nil) {
		return a.NextDose != nil
	}
	if a.NextDose != nil && *a.NextDose != *b.NextDose {
		return *a.NextDose < *b.NextDose
	}
	return aCreated.After(bCreated)
}

func medicationEndedOn(m models.MedicationResponse) string {
	if m.FinishedOn != nil {
		return *m.FinishedOn
	}
	if m.EndDate != nil {
		return *m.EndDate
	}
	return ""
}

// writeMedication читает лекарство заново (после фиксации изменения) и
// отвечает им со статусом 200.
func writeMedication(w http.ResponseWriter, userID string, id uuid.UUID, loc *time.Location) {
	medication, err := database.GetMedicationByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Ошибка получения курса лекарств")
		return
	}
	responses, err := medicationResponses(userID, medication.PetID, []models.MedicationDB{*medication}, loc, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения курса лекарств")
		return
	}
	writeJSON(w, http.StatusOK, responses[0])
}

func GetPetMedicationsHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset, ok := parsePetEventsPaging(r)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметры limit/offset должны быть неотрицательными целыми числами")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}
	items, err := database.GetMedicationsByPetID(petID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения курсов лекарств")
		return
	}
	responses, err := medicationResponses(userID, petID, items, loc, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения курсов лекарств")
		return
	}

	// Порядок зависит от вычисляемого ближайшего приёма, поэтому сортировка и
	// пагинация выполняются здесь.
	order := make([]int, len(responses))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		return medicationListLess(responses[a], responses[b], items[a].CreatedAt, items[b].CreatedAt)
	})
	page := make([]models.MedicationResponse, 0, len(responses))
	for i := offset; i < len(order) && i < offset+limit; i++ {
		page = append(page, responses[order[i]])
	}

	writeJSON(w, http.StatusOK, models.MedicationListResponse{Items: page})
}

// ---------------------------------------------------------------------------
// Набор напоминаний.
// ---------------------------------------------------------------------------

// medicationPlanSchedule — поля расписания настроек набора: действующий этап
// на сегодняшний день пояса настроек.
func medicationPlanSchedule(schedule models.MedicationSchedule, loc *time.Location, tz string, now time.Time) (*database.ReminderPlanSchedule, bool) {
	window, ok := currentMedicationWindow(schedule, calendarDateOf(now, loc))
	if !ok {
		return nil, false
	}
	return planScheduleFromSpec(window.spec(), tz), true
}

// applyMedicationSchedule подставляет в настройки набора лекарства поля
// расписания действующего этапа: они вычисляются из лекарства при чтении и не
// устаревают со сменой этапа. Настройки других источников не меняются.
func applyMedicationSchedule(exec database.Executor, plan *models.ReminderPlanDB, now time.Time) error {
	if plan.Source != models.ReminderSourceMedication || !plan.SourceID.Valid {
		return nil
	}
	medication, err := database.GetMedicationByIDWith(exec, plan.SourceID.UUID, false)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	loc, ok := loadTimeZone(plan.TZ)
	if !ok {
		loc = time.UTC
	}
	schedule, ok := medicationPlanSchedule(medication.MedicationSchedule, loc, plan.TZ, now)
	if !ok {
		return nil
	}
	plan.FrequencyType = schedule.FrequencyType
	plan.Weekdays = schedule.Weekdays
	plan.IntervalDays = schedule.IntervalDays
	plan.Times = schedule.Times
	plan.StartDate = schedule.StartDate
	plan.EndDate = schedule.EndDate
	return nil
}

// createMedicationReminderPlan создаёт набор напоминаний лекарства: настройки
// source=medication с type=medication, value={name}, notes=dosage и не больше
// 60 напоминаний по будущим моментам расписания; записывает ссылку на набор и
// reminders_enabled. created=false, если будущих моментов нет.
func createMedicationReminderPlan(exec database.Executor, userID string, medication models.MedicationDB, loc *time.Location, tz string, now time.Time) (created bool, err error) {
	moments := medicationMoments(medication.MedicationSchedule, loc, now, nil, models.ReminderMaxMomentsPerOperation)
	if len(moments) == 0 {
		return false, nil
	}
	window, _ := currentMedicationWindow(medication.MedicationSchedule, calendarDateOf(now, loc))
	value, err := json.Marshal(map[string]string{"name": medication.Name})
	if err != nil {
		return false, err
	}
	ownerID, err := uuid.Parse(userID)
	if err != nil {
		return false, err
	}
	planID := uuid.New()
	plan := planDataFromRequest(models.ReminderPlanRequest{
		Type:  "medication",
		Value: value,
		Notes: &medication.Dosage,
	}, planID, ownerID, window.spec(), tz)
	plan.Source = models.ReminderSourceMedication
	plan.SourceID = uuid.NullUUID{UUID: medication.ID, Valid: true}
	if err := database.InsertReminderPlanWith(exec, plan, []uuid.UUID{medication.PetID}, moments); err != nil {
		return false, err
	}
	if err := database.SetMedicationReminderPlanIDWith(exec, medication.ID, uuid.NullUUID{UUID: planID, Valid: true}); err != nil {
		return false, err
	}
	enabled := true
	if err := database.UpdateMedicationWith(exec, medication.ID, database.MedicationUpdate{RemindersEnabled: &enabled}); err != nil {
		return false, err
	}
	return true, nil
}

// regenerateMedicationReminders жёстко удаляет будущие незавершённые
// напоминания набора и создаёт их заново по schedule (закрытые моменты
// пропускаются). Без будущих моментов — 400. Возвращает ключи объектов S3 без
// ссылок.
func regenerateMedicationReminders(exec database.Executor, planID uuid.UUID, schedule models.MedicationSchedule, loc *time.Location, now time.Time) (orphanKeys []string, ids []uuid.UUID, moments []models.ReminderMoment, err error) {
	closed, err := database.ListClosedRemindMomentsWith(exec, planID)
	if err != nil {
		return nil, nil, nil, err
	}
	moments = medicationMoments(schedule, loc, now, closed, models.ReminderMaxMomentsPerOperation)
	if len(moments) == 0 {
		return nil, nil, nil, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Расписание не даёт ни одного момента в будущем")
	}
	orphanKeys, err = database.DeleteFutureOpenRemindersWith(exec, planID, now)
	if err != nil {
		return nil, nil, nil, err
	}
	ids, err = database.InsertRemindersWith(exec, planID, moments)
	if err != nil {
		return nil, nil, nil, err
	}
	return orphanKeys, ids, moments, nil
}

// ---------------------------------------------------------------------------
// Создание.
// ---------------------------------------------------------------------------

func CreateMedicationHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req models.CreateMedicationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}
	schedule, msg := validateCreateMedicationRequest(req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	diseaseIDs, msg := diseaseLinkKind.parseIDs(req.DiseaseIDs)
	if msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	allergyIDs, msg := allergyLinkKind.parseIDs(req.AllergyIDs)
	if msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	var vetVisitID uuid.NullUUID
	if req.VetVisitID != nil && *req.VetVisitID != "" {
		id, err := uuid.Parse(*req.VetVisitID)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный vet_visit_id")
			return
		}
		vetVisitID = uuid.NullUUID{UUID: id, Valid: true}
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	if !resolvePetForVetPassportCreate(w, petID, userID) {
		return
	}
	if replayVetPassportCreate(w, database.MedicationTable, petID, idempotencyKey) {
		return
	}

	now := time.Now().UTC()
	var newID uuid.UUID
	err := database.RunInTx(func(tx *sql.Tx) error {
		if err := diseaseLinkKind.ensureOfPet(tx, petID, diseaseIDs); err != nil {
			return err
		}
		if err := allergyLinkKind.ensureOfPet(tx, petID, allergyIDs); err != nil {
			return err
		}
		if err := ensurePetVetVisit(tx, petID, vetVisitID); err != nil {
			return err
		}
		var note sql.NullString
		if req.Note != nil && *req.Note != "" {
			note = sql.NullString{String: *req.Note, Valid: true}
		}
		insert := database.MedicationInsert{
			PetID:              petID,
			UserID:             userID,
			Name:               req.Name,
			Dosage:             req.Dosage,
			MedicationSchedule: schedule,
			VetVisitID:         vetVisitID,
			Note:               note,
			IdempotencyKey:     idempotencyKey,
		}
		id, err := database.InsertMedicationWith(tx, insert)
		if err != nil {
			return err
		}
		newID = id
		if err := database.MedicationDiseaseLinks.InsertWith(tx, id, diseaseIDs); err != nil {
			return err
		}
		if err := database.MedicationAllergyLinks.InsertWith(tx, id, allergyIDs); err != nil {
			return err
		}
		// Расписание без будущих моментов — не ошибка: лекарство сохраняется
		// без набора напоминаний.
		if req.AddReminders == nil || !*req.AddReminders {
			return nil
		}
		_, err = createMedicationReminderPlan(tx, userID, models.MedicationDB{
			ID: id, PetID: petID, Name: req.Name, Dosage: req.Dosage, MedicationSchedule: schedule,
		}, loc, tz, now)
		return err
	})
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) && replayVetPassportCreate(w, database.MedicationTable, petID, idempotencyKey) {
			return
		}
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Не удалось создать курс лекарств")
		return
	}

	writeJSON(w, http.StatusCreated, models.IDResponse{ID: newID.String()})
}

// ---------------------------------------------------------------------------
// Маршрутизация по /medications/{id}.
// ---------------------------------------------------------------------------

// MedicationByIDHandler обрабатывает /medications/{id} (GET/PATCH/DELETE),
// /medications/{id}/reminders (POST/DELETE), /medications/{id}/finish и
// /medications/{id}/resume (POST).
func MedicationByIDHandler(w http.ResponseWriter, r *http.Request) {
	segments := pathSegments(r, "/medications/")
	if len(segments) == 0 {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id курса лекарств")
		return
	}
	id, err := uuid.Parse(segments[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id курса лекарств")
		return
	}

	action := strings.Join(segments[1:], "/")
	switch action {
	case "":
		switch r.Method {
		case http.MethodGet:
			GetMedicationHandler(w, r, id)
		case http.MethodPatch:
			UpdateMedicationHandler(w, r, id)
		case http.MethodDelete:
			DeleteMedicationHandler(w, r, id)
		default:
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		}
	case "reminders":
		switch r.Method {
		case http.MethodPost:
			CreateMedicationRemindersHandler(w, r, id)
		case http.MethodDelete:
			DeleteMedicationRemindersHandler(w, r, id)
		default:
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		}
	case "finish", "resume":
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		if action == "finish" {
			FinishMedicationHandler(w, r, id)
			return
		}
		ResumeMedicationHandler(w, r, id)
	default:
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
	}
}

// resolveWritableMedication находит лекарство по id и проверяет право записи
// через его питомца.
func resolveWritableMedication(w http.ResponseWriter, id uuid.UUID, userID string) (*models.MedicationDB, bool) {
	medication, err := database.GetMedicationByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Ошибка получения курса лекарств")
		return nil, false
	}
	if !resolvePetChildAccess(w, medication.PetID, userID, petNeedWrite, medicationNotFoundMessage) {
		return nil, false
	}
	return medication, true
}

// lockMedicationReminderSet блокирует настройки набора лекарства; Valid=false —
// набора нет.
func lockMedicationReminderSet(exec database.Executor, medication models.MedicationDB) (uuid.NullUUID, error) {
	if !medication.ReminderPlanID.Valid {
		return uuid.NullUUID{}, nil
	}
	found, err := database.LockReminderSetWith(exec, medication.ReminderPlanID.UUID)
	if err != nil || !found {
		return uuid.NullUUID{}, err
	}
	return medication.ReminderPlanID, nil
}

// ---------------------------------------------------------------------------
// Редактирование.
// ---------------------------------------------------------------------------

// mergeMedicationSchedule накладывает поля расписания запроса на текущую
// схему приёма. Переход на «по необходимости» сам убирает даты и этапы.
func mergeMedicationSchedule(current models.MedicationSchedule, req models.UpdateMedicationRequest) (models.MedicationSchedule, string) {
	asNeeded := current.AsNeeded
	if req.AsNeeded != nil {
		asNeeded = *req.AsNeeded
	}

	var startDate, endDate *string
	var stages []models.MedicationStage
	if !asNeeded {
		startDate = nullTimeToDateStrPtr(current.StartDate)
		endDate = nullTimeToDateStrPtr(current.EndDate)
		stages = current.Stages
	}
	if req.StartDate != nil {
		startDate = req.StartDate
	}
	if req.Stages != nil {
		stages = *req.Stages
	}
	if req.EndDate.Set {
		endDate = req.EndDate.Value
	}
	return parseMedicationSchedule(asNeeded, startDate, endDate, stages)
}

// sameMedicationSchedule сравнивает схемы приёма по значению.
func sameMedicationSchedule(a, b models.MedicationSchedule) bool {
	if a.AsNeeded != b.AsNeeded || !sameNullDate(a.StartDate, b.StartDate) || !sameNullDate(a.EndDate, b.EndDate) {
		return false
	}
	aStages, aErr := json.Marshal(canonicalStages(a.Stages))
	bStages, bErr := json.Marshal(canonicalStages(b.Stages))
	return aErr == nil && bErr == nil && string(aStages) == string(bStages)
}

// canonicalStages упорядочивает дни недели и времена этапов: порядок их записи
// на расписание не влияет.
func canonicalStages(stages []models.MedicationStage) []models.MedicationStage {
	result := make([]models.MedicationStage, len(stages))
	for i, stage := range stages {
		stage.Weekdays = sortedCopy(stage.Weekdays)
		times := append([]models.MedicationTimeSlot(nil), stage.Times...)
		for j := range times {
			times[j].Time = normalizeTimeOfDay(times[j].Time)
		}
		sort.SliceStable(times, func(x, y int) bool { return times[x].Time < times[y].Time })
		stage.Times = times
		result[i] = stage
	}
	return result
}

func sameNullDate(a, b sql.NullTime) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || dateOnlyUTC(a.Time).Equal(dateOnlyUTC(b.Time))
}

func nullTimeToDateStrPtr(v sql.NullTime) *string {
	if !v.Valid {
		return nil
	}
	s := v.Time.Format("2006-01-02")
	return &s
}

// UpdateMedicationHandler обрабатывает PATCH /medications/{id}: изменение
// расписания очищает finished_on и при regenerate_reminders пересоздаёт
// будущие напоминания набора; name и dosage применяются к настройкам набора.
func UpdateMedicationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	medication, ok := resolveWritableMedication(w, id, userID)
	if !ok {
		return
	}
	var req models.UpdateMedicationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	bad := func(msg string) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
	}
	if req.Name != nil && !isRequiredText(*req.Name, models.MedicationNameMaxLen) {
		bad("Некорректное значение name")
		return
	}
	if req.Dosage != nil && !isRequiredText(*req.Dosage, models.MedicationDosageMaxLen) {
		bad("Некорректное значение dosage")
		return
	}
	if exceedsLen(req.Note, models.MedicationNoteMaxLen) {
		bad("Поле note превышает допустимую длину")
		return
	}
	var diseaseIDs []uuid.UUID
	if req.DiseaseIDs != nil {
		ids, msg := diseaseLinkKind.parseIDs(*req.DiseaseIDs)
		if msg != "" {
			bad(msg)
			return
		}
		diseaseIDs = ids
	}
	var allergyIDs []uuid.UUID
	if req.AllergyIDs != nil {
		ids, msg := allergyLinkKind.parseIDs(*req.AllergyIDs)
		if msg != "" {
			bad(msg)
			return
		}
		allergyIDs = ids
	}
	var vetVisitID *uuid.NullUUID
	if req.VetVisitID != nil {
		link := uuid.NullUUID{}
		if *req.VetVisitID != "" {
			parsed, err := uuid.Parse(*req.VetVisitID)
			if err != nil {
				bad("Некорректный vet_visit_id")
				return
			}
			link = uuid.NullUUID{UUID: parsed, Valid: true}
		}
		vetVisitID = &link
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	regenerate := req.RegenerateReminders != nil && *req.RegenerateReminders

	now := time.Now().UTC()
	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, medication.ID, true)
		if err != nil {
			return err
		}
		schedule, msg := mergeMedicationSchedule(locked.MedicationSchedule, req)
		if msg != "" {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		}
		changed := !sameMedicationSchedule(locked.MedicationSchedule, schedule)
		plan, err := lockMedicationReminderSet(tx, *locked)
		if err != nil {
			return err
		}
		if changed && plan.Valid && schedule.AsNeeded && !regenerate {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Переход на as_needed при наличии набора напоминаний требует regenerate_reminders=true")
		}

		update := database.MedicationUpdate{Name: req.Name, Dosage: req.Dosage, VetVisitID: vetVisitID}
		if req.Note != nil {
			note := sql.NullString{String: *req.Note, Valid: *req.Note != ""}
			update.Note = &note
		}
		if changed {
			update.Schedule = &schedule
			update.FinishedOn = &sql.NullTime{}
			if schedule.AsNeeded {
				disabled := false
				update.RemindersEnabled = &disabled
			}
		}
		if vetVisitID != nil {
			if err := ensurePetVetVisit(tx, locked.PetID, *vetVisitID); err != nil {
				return err
			}
		}
		if req.DiseaseIDs != nil {
			if err := diseaseLinkKind.ensureOfPet(tx, locked.PetID, diseaseIDs); err != nil {
				return err
			}
			if err := database.MedicationDiseaseLinks.ReplaceVisibleWith(tx, locked.ID, diseaseIDs); err != nil {
				return err
			}
		}
		if req.AllergyIDs != nil {
			if err := allergyLinkKind.ensureOfPet(tx, locked.PetID, allergyIDs); err != nil {
				return err
			}
			if err := database.MedicationAllergyLinks.ReplaceVisibleWith(tx, locked.ID, allergyIDs); err != nil {
				return err
			}
		}
		if err := database.UpdateMedicationWith(tx, locked.ID, update); err != nil {
			return err
		}
		if !plan.Valid {
			return nil
		}

		planUpdate := database.ReminderPlanUpdate{}
		if req.Name != nil {
			value, err := json.Marshal(map[string]string{"name": *req.Name})
			if err != nil {
				return err
			}
			raw := json.RawMessage(value)
			planUpdate.Value = &raw
		}
		if req.Dosage != nil {
			planUpdate.Notes = req.Dosage
		}
		if changed && regenerate {
			if schedule.AsNeeded {
				orphanKeys, err = database.DeleteReminderPlanWith(tx, plan.UUID)
				return err
			}
			keys, _, _, err := regenerateMedicationReminders(tx, plan.UUID, schedule, loc, now)
			if err != nil {
				return err
			}
			orphanKeys = keys
			planUpdate.Schedule, _ = medicationPlanSchedule(schedule, loc, tz, now)
			enabled := true
			if err := database.UpdateMedicationWith(tx, locked.ID, database.MedicationUpdate{RemindersEnabled: &enabled}); err != nil {
				return err
			}
		}
		return database.UpdateReminderPlanWith(tx, plan.UUID, planUpdate)
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Ошибка обновления курса лекарств")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}

// DeleteMedicationHandler обрабатывает DELETE /medications/{id}: мягко удаляет
// лекарство и жёстко — его набор напоминаний. Факты приёма и покупки остаются.
func DeleteMedicationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableMedication(w, id, userID); !ok {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if err := database.SoftDeleteMedicationWith(tx, id); err != nil {
			return err
		}
		if !locked.ReminderPlanID.Valid {
			return nil
		}
		orphanKeys, err = database.DeleteReminderPlanWith(tx, locked.ReminderPlanID.UUID)
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Ошибка удаления курса лекарств")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}

// CreateMedicationRemindersHandler обрабатывает
// POST /medications/{id}/reminders — одна операция для создания и пополнения
// набора напоминаний.
func CreateMedicationRemindersHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	if _, ok := resolveWritableMedication(w, id, userID); !ok {
		return
	}

	now := time.Now().UTC()
	err := database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		bad := func(msg string) error {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		}
		if locked.AsNeeded {
			return bad("У лекарства «по необходимости» нет расписания")
		}
		if medicationIsCompleted(*locked, loc, now) {
			return bad("Приём лекарства завершён")
		}
		plan, err := lockMedicationReminderSet(tx, *locked)
		if err != nil {
			return err
		}
		if !plan.Valid {
			created, err := createMedicationReminderPlan(tx, userID, *locked, loc, tz, now)
			if err != nil {
				return err
			}
			if !created {
				return bad("Расписание не даёт ни одного момента в будущем")
			}
			return nil
		}

		stats, err := database.GetReminderSetStatsWith(tx, []uuid.UUID{plan.UUID}, now)
		if err != nil {
			return err
		}
		moments := medicationAddableReminders(*locked, stats[plan.UUID], loc, now)
		if len(moments) == 0 {
			return nil
		}
		if _, err := database.InsertRemindersWith(tx, plan.UUID, moments); err != nil {
			return err
		}
		schedule, _ := medicationPlanSchedule(locked.MedicationSchedule, loc, tz, now)
		if err := database.UpdateReminderPlanWith(tx, plan.UUID, database.ReminderPlanUpdate{Schedule: schedule}); err != nil {
			return err
		}
		enabled := true
		return database.UpdateMedicationWith(tx, id, database.MedicationUpdate{RemindersEnabled: &enabled})
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Не удалось добавить напоминания")
		return
	}

	writeMedication(w, userID, id, loc)
}

// DeleteMedicationRemindersHandler обрабатывает
// DELETE /medications/{id}/reminders — жёстко удаляет настройки набора со
// всеми напоминаниями и отключает напоминания лекарства.
func DeleteMedicationRemindersHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableMedication(w, id, userID); !ok {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if !locked.ReminderPlanID.Valid && !locked.RemindersEnabled {
			return newReminderHTTPError(http.StatusNotFound, openapi.NOTFOUND, "У курса лекарств нет набора напоминаний")
		}
		disabled := false
		if err := database.UpdateMedicationWith(tx, id, database.MedicationUpdate{RemindersEnabled: &disabled}); err != nil {
			return err
		}
		if !locked.ReminderPlanID.Valid {
			return nil
		}
		orphanKeys, err = database.DeleteReminderPlanWith(tx, locked.ReminderPlanID.UUID)
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Не удалось удалить набор напоминаний")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}

// FinishMedicationHandler обрабатывает POST /medications/{id}/finish:
// записывает finished_on, удаляет будущие незавершённые напоминания и
// отключает напоминания. Прошедшие неотмеченные напоминания и факты остаются.
func FinishMedicationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableMedication(w, id, userID); !ok {
		return
	}
	var req models.FinishMedicationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	date, err := parseDateOnly(req.Date)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат date, ожидается YYYY-MM-DD")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	now := time.Now().UTC()
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if medicationIsCompleted(*locked, loc, now) {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Приём лекарства уже завершён")
		}
		if date.After(calendarDateOf(now, loc)) {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Дата завершения не может быть в будущем")
		}
		if locked.StartDate.Valid && date.Before(dateOnlyUTC(locked.StartDate.Time)) {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Дата завершения не может быть раньше начала приёма")
		}
		disabled := false
		if err := database.UpdateMedicationWith(tx, id, database.MedicationUpdate{
			FinishedOn:       &sql.NullTime{Time: date, Valid: true},
			RemindersEnabled: &disabled,
		}); err != nil {
			return err
		}
		plan, err := lockMedicationReminderSet(tx, *locked)
		if err != nil || !plan.Valid {
			return err
		}
		orphanKeys, err = database.DeleteFutureOpenRemindersWith(tx, plan.UUID, now)
		if err != nil {
			return err
		}
		open, err := database.CountOpenRemindersWith(tx, plan.UUID)
		if err != nil || open > 0 {
			return err
		}
		keys, err := database.DeleteReminderPlanWith(tx, plan.UUID)
		orphanKeys = append(orphanKeys, keys...)
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Не удалось завершить приём")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeMedication(w, userID, id, loc)
}

// ResumeMedicationHandler обрабатывает POST /medications/{id}/resume: очищает
// finished_on; напоминания не восстанавливаются.
func ResumeMedicationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableMedication(w, id, userID); !ok {
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	now := time.Now().UTC()
	err := database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetMedicationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if locked.EndDate.Valid && dateOnlyUTC(locked.EndDate.Time).Before(calendarDateOf(now, loc)) {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Дата окончания приёма уже прошла")
		}
		if !locked.FinishedOn.Valid {
			return nil
		}
		return database.UpdateMedicationWith(tx, id, database.MedicationUpdate{FinishedOn: &sql.NullTime{}})
	})
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Не удалось возобновить приём")
		return
	}

	writeMedication(w, userID, id, loc)
}
