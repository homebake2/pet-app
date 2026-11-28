// Package handlers: напоминания — настройки напоминания (reminder_plan) и
// напоминания по моментам расписания (reminder). Эндпоинты A–J описаны в
// «Напоминания — Backend»: создание, чтение и изменение настроек, удаление
// всех напоминаний или одного, отметка прошедшего, замена одного новой
// записью, ближайшие напоминания (для уведомлений на устройстве и виджета).
//
// Каждая составная операция выполняется в одной транзакции БД; S3-объекты,
// на которые не осталось ссылок, удаляются после фиксации транзакции.
package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"myauthservice/database"
	"myauthservice/eventreg"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const (
	// reminderPlanFileOwnerType/reminderFileOwnerType — owner_type файлов
	// настроек напоминания и напоминания в реестре владельцев (см.
	// handlers/files.go).
	reminderPlanFileOwnerType = database.ReminderPlanFileOwnerType
	reminderFileOwnerType     = database.ReminderFileOwnerType
)

// reminderHTTPError — ошибка проверки, которую надо превратить в конкретный
// HTTP-статус; внутри транзакции она откатывает транзакцию.
type reminderHTTPError struct {
	status  int
	code    openapi.ErrorCodeEnum
	message string
}

func (e *reminderHTTPError) Error() string { return e.message }

func newReminderHTTPError(status int, code openapi.ErrorCodeEnum, message string) error {
	return &reminderHTTPError{status: status, code: code, message: message}
}

// writeReminderTxError отвечает на ошибку транзакции: reminderHTTPError —
// своим статусом, database.ErrForbidden — 403, sql.ErrNoRows — 404,
// остальное — 500.
func writeReminderTxError(w http.ResponseWriter, err error, internalMessage string) {
	var httpErr *reminderHTTPError
	if errors.As(err, &httpErr) {
		writeError(w, httpErr.status, httpErr.code, httpErr.message)
		return
	}
	if errors.Is(err, database.ErrForbidden) {
		writeForbidden(w)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
		return
	}
	writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, internalMessage)
}

// deleteOrphanedObjects удаляет из S3 объекты, на которые не осталось ссылок
// (best-effort, после фиксации транзакции).
func deleteOrphanedObjects(ctx context.Context, objectKeys []string) {
	for _, key := range objectKeys {
		bestEffortDeleteObject(ctx, key)
	}
}

// ---------------------------------------------------------------------------
// Общие проверки данных настроек (те же правила, что у POST /events).
// ---------------------------------------------------------------------------

// validateReminderPlanData проверяет type, value и notes настроек теми же
// правилами, что POST /events: type из справочника, форма value по type,
// длина notes. Пустая строка — данные корректны.
func validateReminderPlanData(eventType string, value json.RawMessage, notes *string) string {
	if !eventreg.IsValidType(eventType) {
		return "Некорректное значение type"
	}
	if msg := validateEventValue(eventType, value); msg != "" {
		return msg
	}
	if !validateNotesLength(notes) {
		return "Поле notes не должно превышать 500 символов"
	}
	return ""
}

func nullStringFromPtr(s *string) sql.NullString {
	if s == nil || *s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

// planDataFromRequest собирает строку reminder_plan из проверенного запроса
// создания и разобранного расписания.
func planDataFromRequest(req models.ReminderPlanRequest, id, ownerID uuid.UUID, spec reminderScheduleSpec, tz string) models.ReminderPlanDB {
	plan := models.ReminderPlanDB{
		ID:            id,
		UserID:        ownerID,
		Source:        models.ReminderSourceManual,
		Type:          req.Type,
		Value:         req.Value,
		Notes:         nullStringFromPtr(req.Notes),
		FrequencyType: spec.FrequencyType,
		Weekdays:      spec.Weekdays,
		Times:         reminderPlanTimes(spec),
		StartDate:     spec.StartDate,
		TZ:            tz,
	}
	if spec.FrequencyType == models.ReminderFrequencyEveryNDays {
		plan.IntervalDays = sql.NullInt64{Int64: int64(spec.IntervalDays), Valid: true}
	}
	if spec.EndDate != nil {
		plan.EndDate = sql.NullTime{Time: *spec.EndDate, Valid: true}
	}
	return plan
}

// planScheduleFromSpec строит запись нового расписания настроек.
func planScheduleFromSpec(spec reminderScheduleSpec, tz string) *database.ReminderPlanSchedule {
	schedule := &database.ReminderPlanSchedule{
		FrequencyType: spec.FrequencyType,
		Weekdays:      spec.Weekdays,
		Times:         reminderPlanTimes(spec),
		StartDate:     spec.StartDate,
		TZ:            tz,
	}
	if spec.FrequencyType == models.ReminderFrequencyEveryNDays {
		schedule.IntervalDays = sql.NullInt64{Int64: int64(spec.IntervalDays), Valid: true}
	}
	if spec.EndDate != nil {
		schedule.EndDate = sql.NullTime{Time: *spec.EndDate, Valid: true}
	}
	return schedule
}

// preparedReminderPlan — проверенный запрос создания настроек: разобранное
// расписание и рассчитанные моменты.
type preparedReminderPlan struct {
	id      uuid.UUID
	ownerID uuid.UUID
	petIDs  []uuid.UUID
	pets    []database.LinkedPet
	req     models.ReminderPlanRequest
	spec    reminderScheduleSpec
	tz      string
	moments []models.ReminderMoment
}

// prepareReminderPlanCreate проверяет запрос создания настроек (формат
// полей, расписание, питомец, type и value) и рассчитывает моменты. tz —
// имя пояса из запроса. Возвращает reminderHTTPError с нужным статусом.
func prepareReminderPlanCreate(userID string, req models.ReminderPlanRequest, tz string, loc *time.Location, now time.Time) (*preparedReminderPlan, error) {
	bad := func(msg string) error {
		return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
	}

	planID, err := uuid.Parse(req.ID)
	if err != nil {
		return nil, bad("Некорректный id настроек (ожидается UUID)")
	}
	if len(req.PetIDs) == 0 || req.Type == "" || len(req.Value) == 0 || req.FrequencyType == "" || req.StartDate == "" {
		return nil, bad("Обязательные поля не заполнены")
	}
	petIDs, msg := parsePetIDs(req.PetIDs)
	if msg != "" {
		return nil, bad(msg)
	}
	ownerID, err := uuid.Parse(userID)
	if err != nil {
		return nil, err
	}
	if eventreg.IsSystemType(req.Type) {
		return nil, bad("Тип " + req.Type + " создаётся только системным флоу")
	}
	if msg := validateReminderPlanData(req.Type, req.Value, req.Notes); msg != "" {
		return nil, bad(msg)
	}
	spec, msg := parseReminderSchedule(reminderScheduleInput{
		FrequencyType: req.FrequencyType,
		Weekdays:      req.Weekdays,
		IntervalDays:  req.IntervalDays,
		Times:         req.Times,
		StartDate:     req.StartDate,
		EndDate:       req.EndDate,
	})
	if msg != "" {
		return nil, bad(msg)
	}

	// Питомец не найден либо чужой — 404, мягко удалён — 400; тип и значения
	// вложенных словарей проверяются по набору питомцев целиком.
	pets, err := resolvePetSet(database.DB, userID, petIDs, true)
	if err != nil {
		return nil, err
	}
	if msg := validateEventForPets(req.Type, req.Value, pets); msg != "" {
		return nil, bad(msg)
	}

	moments := computeReminderMoments(spec, loc, now, nil, models.ReminderMaxMomentsPerOperation)
	if len(moments) == 0 {
		return nil, bad("Расписание не даёт ни одного момента в будущем")
	}

	return &preparedReminderPlan{id: planID, ownerID: ownerID, petIDs: petIDs, pets: pets, req: req, spec: spec, tz: tz, moments: moments}, nil
}

// insertPreparedReminderPlan вставляет настройки и напоминания (источник
// manual).
func insertPreparedReminderPlan(exec database.Executor, p *preparedReminderPlan) error {
	return database.InsertReminderPlanWith(exec, planDataFromRequest(p.req, p.id, p.ownerID, p.spec, p.tz), p.petIDs, p.moments)
}

// ---------------------------------------------------------------------------
// Ответы.
// ---------------------------------------------------------------------------

// planScheduleOptionals возвращает необязательные поля расписания настроек
// (weekdays, interval_days, end_date) в формате ответов API; общая для
// ReminderPlanResponse и ReminderResponse.
func planScheduleOptionals(plan models.ReminderPlanDB) (*[]int, *int, *string) {
	var weekdays *[]int
	if plan.Weekdays != nil {
		w := plan.Weekdays
		weekdays = &w
	}
	var intervalDays *int
	if plan.IntervalDays.Valid {
		v := int(plan.IntervalDays.Int64)
		intervalDays = &v
	}
	var endDate *string
	if plan.EndDate.Valid {
		s := plan.EndDate.Time.Format("2006-01-02")
		endDate = &s
	}
	return weekdays, intervalDays, endDate
}

// buildReminderPlanResponse строит ReminderPlanResponse по настройкам:
// незавершённые напоминания, файлы настроек (с presigned-ссылками) и число
// будущих напоминаний с собственными файлами.
func buildReminderPlanResponse(r *http.Request, viewerID string, plan *database.ReminderPlanFull, now time.Time) (models.ReminderPlanResponse, error) {
	open, err := database.ListOpenRemindersWith(database.DB, plan.ID)
	if err != nil {
		return models.ReminderPlanResponse{}, err
	}
	if err := applyMedicationSchedule(database.DB, &plan.ReminderPlanDB, now); err != nil {
		return models.ReminderPlanResponse{}, err
	}
	author, err := planAuthor(viewerID, plan.ReminderPlanDB, plan.Pets)
	if err != nil {
		return models.ReminderPlanResponse{}, err
	}
	files, err := database.GetFilesForOwnerWith(database.DB, reminderPlanFileOwnerType, plan.ID)
	if err != nil {
		return models.ReminderPlanResponse{}, err
	}
	fileItems, err := presignFileItems(r, files)
	if err != nil {
		return models.ReminderPlanResponse{}, err
	}
	futureWithFiles, err := database.CountFutureRemindersWithOwnFilesWith(database.DB, plan.ID, now)
	if err != nil {
		return models.ReminderPlanResponse{}, err
	}

	resp := models.ReminderPlanResponse{
		ID:            plan.ID.String(),
		Pets:          database.EventPetRefs(plan.Pets),
		Type:          plan.Type,
		Value:         plan.Value,
		FrequencyType: plan.FrequencyType,
		Times:         plan.Times,
		StartDate:     plan.StartDate.Format("2006-01-02"),
		Source:        plan.Source,
		Reminders:     make([]models.ReminderRef, 0, len(open)),
		Files:         fileItems,
		Author:        author,

		FutureRemindersWithFilesCount: futureWithFiles,
	}
	if plan.Notes.Valid {
		resp.Notes = &plan.Notes.String
	}
	resp.Weekdays, resp.IntervalDays, resp.EndDate = planScheduleOptionals(plan.ReminderPlanDB)
	if plan.SourceID.Valid {
		s := plan.SourceID.UUID.String()
		resp.SourceID = &s
	}
	if plan.SourceTitle.Valid {
		resp.SourceTitle = &plan.SourceTitle.String
	}
	for _, reminder := range open {
		resp.Reminders = append(resp.Reminders, models.ReminderRef{
			ID:       reminder.ID.String(),
			RemindAt: reminder.RemindAt.UTC().Format(time.RFC3339),
		})
	}
	return resp, nil
}

// writeReminderPlanByID читает настройки заново (после фиксации транзакции)
// и отвечает ими со статусом status.
func writeReminderPlanByID(w http.ResponseWriter, r *http.Request, status int, planID uuid.UUID, userID string) {
	plan, err := database.GetReminderPlanForUserWith(database.DB, planID, userID, false)
	if err != nil {
		writeReminderTxError(w, err, "Ошибка получения настроек напоминания")
		return
	}
	resp, err := buildReminderPlanResponse(r, userID, plan, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения настроек напоминания")
		return
	}
	writeJSON(w, status, resp)
}

// ---------------------------------------------------------------------------
// Маршрутизация.
// ---------------------------------------------------------------------------

// ReminderPlansHandler обрабатывает POST /reminder-plans.
func ReminderPlansHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}
	CreateReminderPlanHandler(w, r)
}

// ReminderPlanByIDHandler обрабатывает /reminder-plans/{id}: GET, PATCH,
// DELETE.
func ReminderPlanByIDHandler(w http.ResponseWriter, r *http.Request) {
	segments := pathSegments(r, "/reminder-plans/")
	if len(segments) != 1 {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
		return
	}
	planID, err := uuid.Parse(segments[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id настроек напоминания")
		return
	}
	switch r.Method {
	case http.MethodGet:
		GetReminderPlanHandler(w, r, planID)
	case http.MethodPatch:
		UpdateReminderPlanHandler(w, r, planID)
	case http.MethodDelete:
		DeleteReminderPlanHandler(w, r, planID)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// RemindersUpcomingHandler обрабатывает GET /reminders/upcoming.
func RemindersUpcomingHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}
	GetUpcomingRemindersHandler(w, r)
}

// ReminderByIDHandler обрабатывает /reminders/{id} (GET, DELETE),
// /reminders/{id}/complete и /reminders/{id}/detach (POST).
func ReminderByIDHandler(w http.ResponseWriter, r *http.Request) {
	segments := pathSegments(r, "/reminders/")
	if len(segments) == 0 || len(segments) > 2 {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
		return
	}
	reminderID, err := uuid.Parse(segments[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id напоминания")
		return
	}

	if len(segments) == 2 {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		switch segments[1] {
		case "complete":
			CompleteReminderHandler(w, r, reminderID)
		case "detach":
			DetachReminderHandler(w, r, reminderID)
		default:
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
		}
		return
	}

	switch r.Method {
	case http.MethodGet:
		GetReminderHandler(w, r, reminderID)
	case http.MethodDelete:
		DeleteReminderHandler(w, r, reminderID)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// ---------------------------------------------------------------------------
// A. POST /reminder-plans
// ---------------------------------------------------------------------------

// CreateReminderPlanHandler обрабатывает POST /reminder-plans — создаёт
// настройки (source = manual) и напоминания по моментам расписания.
// Клиентский id заменяет Idempotency-Key.
func CreateReminderPlanHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.ReminderPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	// Повтор создания: настройки с таким id уже существуют — инициатору
	// возвращаются они же, чужие — 409.
	if planID, err := uuid.Parse(req.ID); err == nil {
		if handled := replayReminderPlanCreate(w, r, planID, userID); handled {
			return
		}
	}

	prepared, err := prepareReminderPlanCreate(userID, req, tz, loc, time.Now().UTC())
	if err != nil {
		writeReminderTxError(w, err, "Ошибка создания настроек напоминания")
		return
	}

	err = database.RunInTx(func(tx *sql.Tx) error {
		return insertPreparedReminderPlan(tx, prepared)
	})
	if err != nil {
		if database.IsUniqueViolation(err) {
			// Гонка параллельных запросов с одним клиентским id.
			if handled := replayReminderPlanCreate(w, r, prepared.id, userID); handled {
				return
			}
		}
		writeReminderTxError(w, err, "Не удалось создать настройки напоминания")
		return
	}

	writeReminderPlanByID(w, r, http.StatusCreated, prepared.id, userID)
}

// replayReminderPlanCreate отвечает на повтор создания: свои настройки с
// таким id — 201 с теми же данными, чужие — 409. handled=false, если
// настроек с таким id нет (либо при ошибке, которая уже записана в ответ —
// тогда handled=true).
func replayReminderPlanCreate(w http.ResponseWriter, r *http.Request, planID uuid.UUID, userID string) (handled bool) {
	ownerID, err := database.GetReminderPlanOwnerUserID(planID)
	if err == sql.ErrNoRows {
		return false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки настроек напоминания")
		return true
	}
	if ownerID != userID {
		writeError(w, http.StatusConflict, openapi.CONFLICT, "Идентификатор настроек уже занят")
		return true
	}
	writeReminderPlanByID(w, r, http.StatusCreated, planID, userID)
	return true
}

// ---------------------------------------------------------------------------
// B. GET /reminder-plans/{id}
// ---------------------------------------------------------------------------

// GetReminderPlanHandler обрабатывает GET /reminder-plans/{id}.
func GetReminderPlanHandler(w http.ResponseWriter, r *http.Request, planID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	writeReminderPlanByID(w, r, http.StatusOK, planID, userID)
}

// ---------------------------------------------------------------------------
// C. PATCH /reminder-plans/{id}
// ---------------------------------------------------------------------------

// UpdateReminderPlanHandler обрабатывает PATCH /reminder-plans/{id} —
// «Изменить все напоминания»: type/value/notes и/или расписание целиком.
func UpdateReminderPlanHandler(w http.ResponseWriter, r *http.Request, planID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.UpdateReminderPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	// reminder_id — подсказка для ответа, а не поле обновления: проверяется
	// отдельно и не учитывается в «хотя бы одно поле».
	var openReminderID *uuid.UUID
	if req.ReminderID != nil {
		parsed, err := uuid.Parse(*req.ReminderID)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле reminder_id должно быть корректным uuid")
			return
		}
		openReminderID = &parsed
	}

	if req.RepeatIntervalDays != nil || req.Repeat != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Повтор напоминания не принимается: он меняется только в записи вакцинации")
		return
	}

	scheduleGiven := req.FrequencyType != nil || req.Weekdays != nil || req.IntervalDays != nil ||
		req.Times != nil || req.StartDate != nil || req.EndDate.Set
	dataGiven := req.Type != nil || req.Value != nil || req.Notes != nil
	petsGiven := req.PetIDs != nil
	if !scheduleGiven && !dataGiven && !petsGiven {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Необходимо указать хотя бы одно поле для обновления")
		return
	}
	if req.Type != nil && req.Value == nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "При смене type поле value обязательно в этом же запросе")
		return
	}
	if req.Value != nil && len(*req.Value) == 0 {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле value не должно быть пустым")
		return
	}
	if !validateNotesLength(req.Notes) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле notes не должно превышать 500 символов")
		return
	}

	var desiredPetIDs []uuid.UUID
	if petsGiven {
		ids, msg := parsePetIDs(*req.PetIDs)
		if msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		desiredPetIDs = ids
	}

	var spec reminderScheduleSpec
	if scheduleGiven {
		if req.FrequencyType == nil || req.Times == nil || req.StartDate == nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поля расписания передаются только целиком: frequency_type, times и start_date обязательны")
			return
		}
		input := reminderScheduleInput{
			FrequencyType: *req.FrequencyType,
			Times:         *req.Times,
			StartDate:     *req.StartDate,
		}
		if req.Weekdays != nil {
			input.Weekdays = *req.Weekdays
		}
		input.IntervalDays = req.IntervalDays
		if req.EndDate.Set {
			input.EndDate = req.EndDate.Value
		}
		var msg string
		spec, msg = parseReminderSchedule(input)
		if msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
	}

	now := time.Now().UTC()
	var orphanKeys []string
	var responseReminderID *uuid.UUID
	err := database.RunInTx(func(tx *sql.Tx) error {
		responseReminderID = nil
		plan, err := database.GetReminderPlanForWriteWith(tx, planID, userID, true)
		if err != nil {
			return err
		}
		// Момент открытого напоминания до изменений: по нему после пересоздания
		// расписания находится напоминание-преемник.
		var openRemindAt time.Time
		openFound := false
		if openReminderID != nil {
			openRemindAt, openFound, err = database.GetOpenReminderRemindAtWith(tx, planID, *openReminderID)
			if err != nil {
				return err
			}
			if openFound {
				responseReminderID = openReminderID
			}
		}
		bad := func(msg string) error {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		}

		linked := plan.Source != models.ReminderSourceManual
		if linked && dataGiven {
			return bad("Тип, значение и заметка настроек, связанных с записью Ветпаспорта, меняются только через неё")
		}
		if eventreg.IsSystemType(plan.Type) && (req.Type != nil || req.Value != nil) {
			return bad("Тип и значение настроек типа " + plan.Type + " меняются только через запись Ветпаспорта")
		}
		if req.Type != nil && eventreg.IsSystemType(*req.Type) {
			return bad("Тип " + *req.Type + " создаётся только системным флоу")
		}
		if linked && petsGiven {
			return bad("Питомец настроек, связанных с записью Ветпаспорта, меняется только через неё")
		}
		if scheduleGiven {
			if plan.Source == models.ReminderSourceMedication && spec.FrequencyType == models.ReminderFrequencyOnce {
				return bad("Расписание лекарства не может быть разовым")
			}
			if models.IsVaccinationReminderSource(plan.Source) && spec.FrequencyType != models.ReminderFrequencyOnce {
				return bad("Напоминание вакцинации допускает только разовое расписание")
			}
			if plan.Source == models.ReminderSourceVetVisit && spec.FrequencyType != models.ReminderFrequencyOnce {
				return bad("Напоминание визита допускает только разовое расписание")
			}
		}

		// Итоговый набор питомцев: желаемый (привязка и отвязка) либо
		// текущие видимые. Питомец не найден либо чужой — 404, мягко удалён
		// — 400.
		finalPets := plan.Pets
		if petsGiven {
			finalPets, err = resolvePetSet(tx, userID, desiredPetIDs, true)
			if err != nil {
				return err
			}
		}

		// Тип, значение и применимость к видам питомцев — теми же правилами,
		// что при создании, по итоговому набору (в том числе для сохранённых
		// type/value, если привязывается новый питомец).
		effectiveType := plan.Type
		if req.Type != nil {
			effectiveType = *req.Type
		}
		value := plan.Value
		if req.Value != nil {
			value = *req.Value
		}
		if req.Type != nil || req.Value != nil {
			if !eventreg.IsValidType(effectiveType) {
				return bad("Некорректное значение type")
			}
			if msg := validateEventValue(effectiveType, value); msg != "" {
				return bad(msg)
			}
		}
		if req.Type != nil || req.Value != nil || hasNewPets(plan.Pets, finalPets) {
			if msg := validateEventForPets(effectiveType, value, finalPets); msg != "" {
				return bad(msg)
			}
		}

		update := database.ReminderPlanUpdate{Type: req.Type, Value: req.Value, Notes: req.Notes}

		if scheduleGiven {
			var med *models.MedicationDB
			if plan.Source == models.ReminderSourceMedication && plan.SourceID.Valid {
				med, err = database.GetMedicationByIDWith(tx, plan.SourceID.UUID, true)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if med != nil && len(med.Stages) > 1 {
					return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Расписание лекарства из нескольких этапов меняется только в лекарстве")
				}
			}
			// Расписание набора лекарства сравнивается с тем, что клиент видит:
			// с действующим этапом лекарства.
			current := plan.ReminderPlanDB
			if err := applyMedicationSchedule(tx, &current, now); err != nil {
				return err
			}

			if !sameReminderSchedule(spec, current, tz) {
				change := planReschedule{plan: plan.ReminderPlanDB, medication: med, spec: spec, loc: loc, tz: tz, now: now}
				result, err := change.apply(tx)
				if err != nil {
					return err
				}
				orphanKeys = result.orphanKeys
				update.Schedule = result.schedule

				if openFound {
					_, stillOpen, err := database.GetOpenReminderRemindAtWith(tx, planID, *openReminderID)
					if err != nil {
						return err
					}
					if !stillOpen {
						responseReminderID = successorReminderID(result.moments, result.newIDs, openRemindAt)
					}
				}
			}
		}

		if petsGiven {
			if err := database.SyncReminderPlanPetsWith(tx, planID, desiredPetIDs); err != nil {
				return err
			}
		}
		return database.UpdateReminderPlanWith(tx, planID, update)
	})
	if err != nil {
		writeReminderTxError(w, err, "Не удалось изменить настройки напоминания")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	resp := models.UpdateReminderPlanResponse{}
	if responseReminderID != nil {
		id := responseReminderID.String()
		resp.ReminderID = &id
	}
	writeJSON(w, http.StatusOK, resp)
}

// successorReminderID выбирает напоминание, которое после пересоздания
// расписания представляет удалённое напоминание на момент remindAt: созданное
// на тот же момент, а если такого нет — первое по remind_at. newIDs идут в
// порядке moments.
func successorReminderID(moments []models.ReminderMoment, newIDs []uuid.UUID, remindAt time.Time) *uuid.UUID {
	if len(moments) == 0 || len(moments) != len(newIDs) {
		return nil
	}
	earliest := 0
	for i, m := range moments {
		if m.RemindAt.Equal(remindAt) {
			id := newIDs[i]
			return &id
		}
		if m.RemindAt.Before(moments[earliest].RemindAt) {
			earliest = i
		}
	}
	id := newIDs[earliest]
	return &id
}

// planReschedule — «Изменить все» с новым расписанием: пересоздание
// напоминаний настроек и применение расписания к записи-владельцу.
type planReschedule struct {
	plan models.ReminderPlanDB
	// medication — лекарство набора (source = medication), заблокированное в
	// этой транзакции.
	medication *models.MedicationDB
	spec       reminderScheduleSpec
	loc        *time.Location
	tz         string
	now        time.Time
}

type planRescheduleResult struct {
	// schedule — поля расписания, записываемые в настройки; nil — настройки
	// уже обновлены.
	schedule   *database.ReminderPlanSchedule
	moments    []models.ReminderMoment
	newIDs     []uuid.UUID
	orphanKeys []string
}

func (c planReschedule) apply(tx *sql.Tx) (planRescheduleResult, error) {
	var result planRescheduleResult

	// У напоминания визита меняется только момент: само напоминание и его
	// файлы сохраняются.
	if c.plan.Source == models.ReminderSourceVetVisit {
		return result, rescheduleVisitPlanFromCalendar(tx, c.plan, c.spec, c.loc, c.tz, c.now)
	}

	if c.plan.Source == models.ReminderSourceMedication && c.medication != nil {
		return c.applyToMedication(tx)
	}

	closed, err := database.ListClosedRemindMomentsWith(tx, c.plan.ID)
	if err != nil {
		return result, err
	}
	result.moments = computeReminderMoments(c.spec, c.loc, c.now, closed, models.ReminderMaxMomentsPerOperation)
	if len(result.moments) == 0 {
		return result, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Расписание не даёт ни одного момента в будущем")
	}
	result.orphanKeys, err = database.DeleteFutureOpenRemindersWith(tx, c.plan.ID, c.now)
	if err != nil {
		return result, err
	}
	result.newIDs, err = database.InsertRemindersWith(tx, c.plan.ID, result.moments)
	if err != nil {
		return result, err
	}
	result.schedule = planScheduleFromSpec(c.spec, c.tz)

	if models.IsVaccinationReminderSource(c.plan.Source) && c.plan.SourceID.Valid {
		return result, applyScheduleToVaccination(tx, c.plan, c.spec, c.loc)
	}
	return result, nil
}

// applyToMedication применяет расписание из календаря к лекарству из одного
// этапа: даты и поля этапа заменяются переданными, у оставшихся времён
// сохраняется доза, finished_on очищается.
func (c planReschedule) applyToMedication(tx *sql.Tx) (planRescheduleResult, error) {
	var result planRescheduleResult
	doses := make(map[string]*string)
	for _, stage := range c.medication.Stages {
		for _, slot := range stage.Times {
			doses[normalizeTimeOfDay(slot.Time)] = slot.DoseNote
		}
	}
	stage := models.MedicationStage{FrequencyType: c.spec.FrequencyType, Weekdays: c.spec.Weekdays}
	if c.spec.FrequencyType == models.ReminderFrequencyEveryNDays {
		interval := c.spec.IntervalDays
		stage.IntervalDays = &interval
	}
	for _, t := range c.spec.Times {
		stage.Times = append(stage.Times, models.MedicationTimeSlot{Time: t.Time, DoseNote: doses[t.Time]})
	}
	schedule := models.MedicationSchedule{
		StartDate: sql.NullTime{Time: c.spec.StartDate, Valid: true},
		Stages:    []models.MedicationStage{stage},
	}
	if c.spec.EndDate != nil {
		schedule.EndDate = sql.NullTime{Time: *c.spec.EndDate, Valid: true}
	}

	var err error
	result.orphanKeys, result.newIDs, result.moments, err = regenerateMedicationReminders(tx, c.plan.ID, schedule, c.loc, c.now)
	if err != nil {
		return result, err
	}
	result.schedule, _ = medicationPlanSchedule(schedule, c.loc, c.tz, c.now)
	enabled := true
	return result, database.UpdateMedicationWith(tx, c.medication.ID, database.MedicationUpdate{
		Schedule:         &schedule,
		FinishedOn:       &sql.NullTime{},
		RemindersEnabled: &enabled,
	})
}

// ---------------------------------------------------------------------------
// D. DELETE /reminder-plans/{id}
// ---------------------------------------------------------------------------

// DeleteReminderPlanHandler обрабатывает DELETE /reminder-plans/{id} —
// жёстко удаляет настройки, все их напоминания и файлы.
func DeleteReminderPlanHandler(w http.ResponseWriter, r *http.Request, planID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		plan, err := database.GetReminderPlanForWriteWith(tx, planID, userID, true)
		if err != nil {
			return err
		}
		// «Удалить все» напоминания лекарства — отказ от напоминаний, а не их
		// исчерпание.
		if plan.Source == models.ReminderSourceMedication && plan.SourceID.Valid {
			disabled := false
			if err := database.UpdateMedicationWith(tx, plan.SourceID.UUID, database.MedicationUpdate{RemindersEnabled: &disabled}); err != nil {
				return err
			}
		}
		orphanKeys, err = database.DeleteReminderPlanWith(tx, planID)
		return err
	})
	if err != nil {
		writeReminderTxError(w, err, "Не удалось удалить настройки напоминания")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// E. GET /reminders/{id}
// ---------------------------------------------------------------------------

// GetReminderHandler обрабатывает GET /reminders/{id} — одно незавершённое
// напоминание с данными его настроек (форма «Изменить это»).
func GetReminderHandler(w http.ResponseWriter, r *http.Request, reminderID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	full, err := database.GetReminderForUserWith(database.DB, reminderID, userID, false)
	if err != nil {
		writeReminderTxError(w, err, "Ошибка получения напоминания")
		return
	}
	if full.Reminder.ClosedAt.Valid {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Напоминание не найдено")
		return
	}

	planFiles, err := database.GetFilesForOwnerWith(database.DB, reminderPlanFileOwnerType, full.Plan.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения файлов напоминания")
		return
	}
	ownFiles, err := database.GetFilesForOwnerWith(database.DB, reminderFileOwnerType, full.Reminder.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения файлов напоминания")
		return
	}
	planFileItems, err := presignFileItems(r, planFiles)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на файл напоминания")
		return
	}
	ownFileItems, err := presignFileItems(r, ownFiles)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на файл напоминания")
		return
	}
	unclosed, err := database.CountOpenRemindersWith(database.DB, full.Plan.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминания")
		return
	}

	if err := applyMedicationSchedule(database.DB, &full.Plan, time.Now().UTC()); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминания")
		return
	}

	author, err := planAuthor(userID, full.Plan, full.Pets)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения автора напоминания")
		return
	}

	resp := models.ReminderResponse{
		Author:            author,
		ID:                full.Reminder.ID.String(),
		PlanID:            full.Plan.ID.String(),
		RemindAt:          full.Reminder.RemindAt.UTC().Format(time.RFC3339),
		Type:              full.Plan.Type,
		Value:             full.Plan.Value,
		Notes:             effectiveReminderNotes(full.Reminder.Notes, full.Plan.Notes),
		Pets:              database.EventPetRefs(full.Pets),
		PlanSource:        full.Plan.Source,
		FrequencyType:     full.Plan.FrequencyType,
		Times:             full.Plan.Times,
		StartDate:         full.Plan.StartDate.Format("2006-01-02"),
		PlanFiles:         planFileItems,
		Files:             ownFileItems,
		PlanUnclosedCount: unclosed,
	}
	resp.Weekdays, resp.IntervalDays, resp.EndDate = planScheduleOptionals(full.Plan)
	if full.SourceTitle.Valid {
		resp.PlanSourceTitle = &full.SourceTitle.String
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// F. DELETE /reminders/{id}
// ---------------------------------------------------------------------------

// DeleteReminderHandler обрабатывает DELETE /reminders/{id} — закрывает
// напоминание без факта (close_reason = deleted) и удаляет его собственные
// файлы; опустевшие настройки удаляются.
func DeleteReminderHandler(w http.ResponseWriter, r *http.Request, reminderID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		full, err := database.GetReminderForWriteWith(tx, reminderID, userID, true)
		if err != nil {
			return err
		}
		if full.Reminder.ClosedAt.Valid {
			return sql.ErrNoRows
		}
		orphanKeys, _, err = database.CloseReminderWith(tx, full.Reminder, models.ReminderCloseDeleted, uuid.NullUUID{}, time.Now().UTC())
		return err
	})
	if err != nil {
		writeReminderTxError(w, err, "Не удалось удалить напоминание")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// G. POST /reminders/{id}/complete
// ---------------------------------------------------------------------------

// CompleteReminderHandler обрабатывает POST /reminders/{id}/complete —
// закрывает прошедшее напоминание как «выполнено» (создаётся факт) либо «не
// выполнено».
func CompleteReminderHandler(w http.ResponseWriter, r *http.Request, reminderID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.CompleteReminderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if req.Done == nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле done обязательно")
		return
	}
	done := *req.Done

	hasPerformedDate := req.PerformedDate != nil && *req.PerformedDate != ""
	hasPerformedTime := req.PerformedTime != nil && *req.PerformedTime != ""
	if (hasPerformedDate || hasPerformedTime) && !done {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поля performed_date и performed_time допускаются только при done = true")
		return
	}
	if hasPerformedTime && !hasPerformedDate {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле performed_time допускается только вместе с performed_date")
		return
	}
	var performedDate time.Time
	if hasPerformedDate {
		parsed, err := parseDateOnly(*req.PerformedDate)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_date, ожидается YYYY-MM-DD")
			return
		}
		performedDate = parsed
	}
	if hasPerformedTime && !isValidTimeOfDay(*req.PerformedTime) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_time, ожидается HH:MM[:SS]")
		return
	}

	var factEventID uuid.NullUUID
	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		full, err := database.GetReminderForWriteWith(tx, reminderID, userID, true)
		if err != nil {
			return err
		}
		reminder := full.Reminder

		// Повторный вызов: напоминание уже закрыто как выполненное либо
		// невыполненное — тот же ответ, ничего не создаётся. Закрытое как
		// удалённое либо заменённое — 404.
		if reminder.ClosedAt.Valid {
			reason := reminder.CloseReason.String
			if reason == models.ReminderCloseDone || reason == models.ReminderCloseSkipped {
				factEventID = reminder.FactEventID
				return nil
			}
			return sql.ErrNoRows
		}

		now := time.Now().UTC()
		if reminder.RemindAt.After(now) {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Напоминание ещё не наступило")
		}

		// Напоминание визита: факт создаётся не из напоминания, а по визиту.
		if full.Plan.Source == models.ReminderSourceVetVisit {
			factEventID, orphanKeys, err = completeVisitReminder(tx, userID, full, done, now)
			return err
		}

		reason := models.ReminderCloseSkipped
		// completedOn — дата фактического выполнения в поясе настроек (для
		// завершения вакцинации).
		var completedOn time.Time
		if done {
			reason = models.ReminderCloseDone
			notes := effectiveReminderNotes(reminder.Notes, full.Plan.Notes)
			factValue, err := factValueFromPlanValue(full.Plan.Type, full.Plan.Value)
			if err != nil {
				return err
			}
			planLoc, locErr := time.LoadLocation(full.Plan.TZ)
			if locErr != nil {
				planLoc = time.UTC
			}
			factDate := reminder.RemindAt.UTC()
			dateOnly := false
			remindLocal := reminder.RemindAt.In(planLoc)
			completedOn = time.Date(remindLocal.Year(), remindLocal.Month(), remindLocal.Day(), 0, 0, 0, 0, time.UTC)
			if hasPerformedDate {
				var performedTime sql.NullString
				if hasPerformedTime {
					performedTime = database.TimeOfDayHHMM(req.PerformedTime)
				}
				eventDate, hasTime, err := vaccinationFactFields(performedDate, performedTime, planLoc, now, "Дата выполнения не может быть в будущем")
				if err != nil {
					return err
				}
				factDate, dateOnly, completedOn = eventDate, !hasTime, performedDate
			}
			// Факт приёма напоминания лекарства связан с лекарством.
			var medicationID uuid.NullUUID
			if full.Plan.Source == models.ReminderSourceMedication {
				medicationID = full.Plan.SourceID
			}
			// Один факт, привязанный к видимым питомцам настроек на момент
			// отметки.
			eventID, err := database.InsertEventWith(tx, userID, petIDsOf(full.Pets), models.EventFields{
				Date:         factDate.Format(time.RFC3339),
				Type:         full.Plan.Type,
				Notes:        notes,
				Value:        factValue,
				DateOnly:     dateOnly,
				MedicationID: medicationID,
			}, "")
			if err != nil {
				return err
			}
			if err := database.CopyEventFilesFromReminderWith(tx, userID, full.Plan.ID, reminder.ID, eventID); err != nil {
				return err
			}
			factEventID = uuid.NullUUID{UUID: eventID, Valid: true}
		}

		// Отметка «выполнено» напоминания на следующую вакцинацию завершает
		// вакцинацию (см. findVaccinationCompletion): основное
		// напоминание определяется до закрытия — вместе с опустевшими
		// настройками обнуляется vaccination.next_plan_id.
		var completion *vaccinationCompletion
		if done {
			completion, err = findVaccinationCompletion(tx, full.Plan)
			if err != nil {
				return err
			}
		}

		var closeErr error
		orphanKeys, _, closeErr = database.CloseReminderWith(tx, reminder, reason, factEventID, now)
		if closeErr != nil {
			return closeErr
		}

		if completion != nil {
			keys, err := completion.apply(tx, now, completedOn)
			if err != nil {
				return err
			}
			orphanKeys = append(orphanKeys, keys...)
		}
		return nil
	})
	if err != nil {
		writeReminderTxError(w, err, "Не удалось закрыть напоминание")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	resp := models.CompleteReminderResponse{}
	if factEventID.Valid {
		s := factEventID.UUID.String()
		resp.FactEventID = &s
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// H. POST /reminders/{id}/detach
// ---------------------------------------------------------------------------

// DetachReminderHandler обрабатывает POST /reminders/{id}/detach — заменяет
// одно напоминание новой независимой записью: фактом либо новыми
// настройками со своим расписанием. Исходное напоминание закрывается без
// факта (close_reason = replaced).
func DetachReminderHandler(w http.ResponseWriter, r *http.Request, reminderID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" || !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key обязателен и должен быть валидным UUID v4")
		return
	}

	var req models.DetachReminderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if (req.Event == nil) == (req.Plan == nil) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Необходимо передать ровно одно из полей event и plan")
		return
	}

	var loc *time.Location
	tz := r.URL.Query().Get("tz")
	if req.Plan != nil {
		var ok bool
		loc, ok = parseTimeZoneParam(w, r)
		if !ok {
			return
		}
	}

	now := time.Now().UTC()

	// Данные новой записи проверяются до транзакции (формат полей,
	// расписание, виды питомца).
	var preparedEvent *preparedDetachEvent
	var preparedPlan *preparedReminderPlan

	// Напоминание, которого уже нет (повтор после успешного выполнения):
	// факт с таким Idempotency-Key либо настройки с таким id возвращаются
	// вместо 404.
	existing, err := database.GetReminderForUserWith(database.DB, reminderID, userID, false)
	if err != nil && err != sql.ErrNoRows {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминания")
		return
	}
	if err == sql.ErrNoRows || existing.Reminder.ClosedAt.Valid {
		if replayDetach(w, r, req, idempotencyKey, userID) {
			return
		}
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Напоминание не найдено")
		return
	}

	if req.Event != nil {
		preparedEvent, err = prepareDetachEvent(userID, *req.Event, now)
	} else {
		preparedPlan, err = prepareReminderPlanCreate(userID, *req.Plan, tz, loc, now)
	}
	if err != nil {
		writeReminderTxError(w, err, "Не удалось заменить напоминание")
		return
	}

	var newEventID, newPlanID uuid.UUID
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		full, err := database.GetReminderForWriteWith(tx, reminderID, userID, true)
		if err != nil {
			return err
		}
		if full.Reminder.ClosedAt.Valid {
			return sql.ErrNoRows
		}
		if models.IsVaccinationReminderSource(full.Plan.Source) {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Замена напоминания вакцинации недоступна: измените его через «Изменить все»")
		}
		if full.Plan.Source == models.ReminderSourceVetVisit {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Замена напоминания визита недоступна: измените визит или «Изменить все»")
		}
		newType := ""
		var newPetIDs []uuid.UUID
		if preparedEvent != nil {
			newType = preparedEvent.req.Type
			newPetIDs = preparedEvent.petIDs
		} else {
			newType = preparedPlan.req.Type
			newPetIDs = preparedPlan.petIDs
		}
		if full.Plan.Source == models.ReminderSourceMedication {
			if newType != full.Plan.Type {
				return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Тип новой записи должен совпадать с типом напоминания лекарства")
			}
			// Настройки лекарства принадлежат записи Ветпаспорта конкретного
			// питомца: новая запись привязывается только к нему.
			medicationPets := petIDsOf(full.Pets)
			if len(newPetIDs) != 1 || len(medicationPets) != 1 || newPetIDs[0] != medicationPets[0] {
				return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Новая запись для напоминания лекарства привязывается только к питомцу лекарства")
			}
		}

		if preparedEvent != nil {
			fields := preparedEvent.req.Fields()
			fields.MedicationID = preparedEvent.medicationID
			newEventID, err = database.InsertEventWith(tx, userID, preparedEvent.petIDs, fields, idempotencyKey)
			if err != nil {
				return err
			}
			if err := database.CopyEventFilesFromReminderWith(tx, userID, full.Plan.ID, full.Reminder.ID, newEventID); err != nil {
				return err
			}
		} else {
			if err := insertPreparedReminderPlan(tx, preparedPlan); err != nil {
				return err
			}
			newPlanID = preparedPlan.id
			if err := database.CopyPlanFilesFromReminderWith(tx, userID, full.Plan.ID, full.Reminder.ID, newPlanID); err != nil {
				return err
			}
		}

		orphanKeys, _, err = database.CloseReminderWith(tx, full.Reminder, models.ReminderCloseReplaced, uuid.NullUUID{}, now)
		return err
	})
	if err != nil {
		if database.IsUniqueViolation(err) {
			// Гонка повторов с одним ключом либо занятый чужими настройками
			// id.
			if replayDetach(w, r, req, idempotencyKey, userID) {
				return
			}
			writeError(w, http.StatusConflict, openapi.CONFLICT, "Идентификатор настроек уже занят")
			return
		}
		writeReminderTxError(w, err, "Не удалось заменить напоминание")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	if preparedEvent != nil {
		writeDetachEventResponse(w, r, userID, newEventID)
		return
	}
	plan, err := database.GetReminderPlanForUserWith(database.DB, newPlanID, userID, false)
	if err != nil {
		writeReminderTxError(w, err, "Ошибка получения настроек напоминания")
		return
	}
	resp, err := buildReminderPlanResponse(r, userID, plan, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения настроек напоминания")
		return
	}
	writeJSON(w, http.StatusCreated, models.DetachReminderResponse{Plan: &resp})
}

// preparedDetachEvent — проверенное тело event запроса замены.
type preparedDetachEvent struct {
	req          models.CreateEventRequest
	petIDs       []uuid.UUID
	medicationID uuid.NullUUID
}

// prepareDetachEvent проверяет тело event запроса замены теми же правилами,
// что POST /events (включая дату факта и набор питомцев). Набор питомцев
// новой записи задаётся пользователем и может отличаться от набора
// заменяемого напоминания; для настроек лекарства совпадение с питомцем
// лекарства проверяется в транзакции замены.
func prepareDetachEvent(userID string, req models.CreateEventRequest, now time.Time) (*preparedDetachEvent, error) {
	bad := func(msg string) error {
		return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
	}
	if len(req.PetIDs) == 0 || req.Date == "" || req.Type == "" || len(req.Value) == 0 {
		return nil, bad("Обязательные поля не заполнены")
	}
	if !eventreg.IsValidType(req.Type) {
		return nil, bad("Некорректное значение type")
	}
	if eventreg.IsSystemType(req.Type) {
		return nil, bad("Тип " + req.Type + " создаётся только системным флоу")
	}
	date, err := parseEventDate(req.Date)
	if err != nil {
		return nil, bad("Некорректный формат даты")
	}
	if msg := validateEventValue(req.Type, req.Value); msg != "" {
		return nil, bad(msg)
	}
	if !validateNotesLength(req.Notes) {
		return nil, bad("Поле notes не должно превышать 500 символов")
	}
	if msg := validateFactDate(date); msg != "" {
		return nil, bad(msg)
	}
	petIDs, msg := parsePetIDs(req.PetIDs)
	if msg != "" {
		return nil, bad(msg)
	}
	pets, err := resolvePetSet(database.DB, userID, petIDs, true)
	if err != nil {
		return nil, err
	}
	if msg := validateEventForPets(req.Type, req.Value, pets); msg != "" {
		return nil, bad(msg)
	}
	medicationID, err := resolveEventMedication(database.DB, req.MedicationID, req.Type, req.Value, petIDs)
	if err != nil {
		return nil, err
	}
	return &preparedDetachEvent{req: req, petIDs: petIDs, medicationID: medicationID}, nil
}

// replayDetach отвечает на повтор замены после успешного выполнения:
// возвращает ранее созданный факт пользователя с тем же Idempotency-Key либо
// настройки с тем же клиентским id. handled=false, если ничего не найдено.
func replayDetach(w http.ResponseWriter, r *http.Request, req models.DetachReminderRequest, idempotencyKey, userID string) (handled bool) {
	if req.Event != nil {
		eventFull, err := database.GetEventByUserIDAndIdempotencyKey(userID, idempotencyKey)
		if err != nil {
			return false
		}
		response, ok := buildEventResponse(w, r, userID, eventFull)
		if !ok {
			return true
		}
		writeJSON(w, http.StatusCreated, models.DetachReminderResponse{Event: &response})
		return true
	}

	planID, err := uuid.Parse(req.Plan.ID)
	if err != nil {
		return false
	}
	plan, err := database.GetReminderPlanForUserWith(database.DB, planID, userID, false)
	if err != nil {
		return false
	}
	resp, err := buildReminderPlanResponse(r, userID, plan, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения настроек напоминания")
		return true
	}
	writeJSON(w, http.StatusCreated, models.DetachReminderResponse{Plan: &resp})
	return true
}

// writeDetachEventResponse читает созданный факт и отвечает 201 с ним.
func writeDetachEventResponse(w http.ResponseWriter, r *http.Request, userID string, eventID uuid.UUID) {
	eventFull, err := database.GetEventFullByID(eventID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Событие создано, но не удалось получить его данные")
		return
	}
	response, ok := buildEventResponse(w, r, userID, eventFull)
	if !ok {
		return
	}
	writeJSON(w, http.StatusCreated, models.DetachReminderResponse{Event: &response})
}

// ---------------------------------------------------------------------------
// I, J. Ближайшие напоминания.
// ---------------------------------------------------------------------------

// parseUpcomingLimit разбирает необязательный query-параметр limit: целое
// 1..max, по умолчанию def.
func parseUpcomingLimit(r *http.Request, def, max int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > max {
		return 0, false
	}
	return v, true
}

// GetUpcomingRemindersHandler обрабатывает GET /reminders/upcoming —
// ближайшие незавершённые напоминания (remind_at >= now) по всем не мягко
// удалённым питомцам пользователя, для уведомлений на устройстве.
func GetUpcomingRemindersHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, ok := parseUpcomingLimit(r, models.ReminderUpcomingDefaultLimit, models.ReminderUpcomingMaxLimit)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметр limit должен быть целым числом от 1 до 64")
		return
	}

	now := time.Now().UTC()
	rows, err := database.GetUpcomingRemindersByUserID(userID, now, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминаний")
		return
	}
	pastRepeating, err := database.GetPastRepeatingRemindersByUserID(userID, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминаний")
		return
	}
	items := buildUpcomingItems(rows, pastRepeating, now, limit)
	if err := setRemainingAfter(items, rows, now); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминаний")
		return
	}
	writeJSON(w, http.StatusOK, models.UpcomingRemindersResponse{Items: items})
}

// GetPetUpcomingRemindersHandler обрабатывает
// GET /pet/{id}/reminders/upcoming — ближайшие незавершённые напоминания
// одного питомца (для виджета).
func GetPetUpcomingRemindersHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, ok := parseUpcomingLimit(r, models.PetReminderUpcomingDefaultLimit, models.PetReminderUpcomingMaxLimit)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметр limit должен быть целым числом от 1 до 10")
		return
	}
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}

	rows, err := database.GetUpcomingRemindersByPetID(userID, petID, time.Now().UTC(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминаний")
		return
	}
	items := make([]models.PetUpcomingReminderItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, models.PetUpcomingReminderItem{
			ID:       row.ID.String(),
			PlanID:   row.PlanID.String(),
			RemindAt: row.RemindAt.UTC().Format(time.RFC3339),
			Type:     row.Type,
		})
	}
	writeJSON(w, http.StatusOK, models.PetUpcomingRemindersResponse{Items: items})
}

// factValueFromPlanValue возвращает value факта, создаваемого отметкой
// «выполнено»: value настроек как есть, кроме type=vaccination — у факта нет
// value.vaccination_date (дату следующей вакцинации хранят только дополнительные
// напоминания).
func factValueFromPlanValue(eventType string, value json.RawMessage) (json.RawMessage, error) {
	if eventType != "vaccination" {
		return value, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		return nil, err
	}
	_, hasDate := fields["vaccination_date"]
	_, hasLegacy := fields["vaccination_at"]
	if !hasDate && !hasLegacy {
		return value, nil
	}
	delete(fields, "vaccination_date")
	delete(fields, "vaccination_at")
	return json.Marshal(fields)
}

// reminderRepeatsMax — максимум повторов напоминания на следующую
// вакцинацию.
const reminderRepeatsMax = 14

// reminderRepeatMoments возвращает моменты повторов незакрытого напоминания
// с повтором каждые intervalDays суток: remindAt + k·N суток по местному
// времени пояса настроек (время суток сохраняется при переходе на
// летнее/зимнее время), k = 1…14.
func reminderRepeatMoments(remindAt time.Time, intervalDays int, loc *time.Location) []time.Time {
	local := remindAt.In(loc)
	timeOfDay := local.Format("15:04:05")
	moments := make([]time.Time, 0, reminderRepeatsMax)
	for k := 1; k <= reminderRepeatsMax; k++ {
		day := time.Date(local.Year(), local.Month(), local.Day()+k*intervalDays, 0, 0, 0, 0, time.UTC)
		moments = append(moments, localMoment(day, timeOfDay, loc))
	}
	return moments
}

// buildUpcomingItems собирает ответ GET /reminders/upcoming: сами будущие
// напоминания (repeat_index 0) и повторы незакрытых напоминаний с повтором —
// как будущих, так и уже наступивших (pastRepeating), — с моментом не раньше
// now. Результат отсортирован по remind_at, при равенстве — по id, затем по
// repeat_index, и усечён до limit.
func buildUpcomingItems(upcoming, pastRepeating []database.ReminderCalendarRow, now time.Time, limit int) []models.UpcomingReminderItem {
	items := make([]models.UpcomingReminderItem, 0, len(upcoming))
	add := func(row database.ReminderCalendarRow, remindAt time.Time, index int) {
		items = append(items, models.UpcomingReminderItem{
			ID:          row.ID.String(),
			PlanID:      row.PlanID.String(),
			RemindAt:    remindAt.UTC().Format(time.RFC3339),
			Pets:        database.EventPetRefs(row.Pets),
			Type:        row.Type,
			Value:       row.Value,
			RepeatIndex: index,
		})
	}
	addRepeats := func(row database.ReminderCalendarRow) {
		if !row.RepeatIntervalDays.Valid {
			return
		}
		loc, err := time.LoadLocation(row.PlanTZ)
		if err != nil {
			return
		}
		for i, moment := range reminderRepeatMoments(row.RemindAt, int(row.RepeatIntervalDays.Int64), loc) {
			if moment.Before(now) {
				continue
			}
			add(row, moment, i+1)
		}
	}
	for _, row := range upcoming {
		add(row, row.RemindAt, 0)
		addRepeats(row)
	}
	for _, row := range pastRepeating {
		addRepeats(row)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].RemindAt != items[j].RemindAt {
			return items[i].RemindAt < items[j].RemindAt
		}
		if items[i].ID != items[j].ID {
			return items[i].ID < items[j].ID
		}
		return items[i].RepeatIndex < items[j].RepeatIndex
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}
