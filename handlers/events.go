package handlers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"myauthservice/database"
	"myauthservice/eventreg"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	maxActivitiesRange = 366 * 24 * time.Hour
	maxEventFieldLen   = 500
)

// parseEventDateRange разбирает границы периода from/to (YYYY-MM-DD) —
// общий код для GET /activities, GET /activities/calendar и GET
// /events/stats: формат и ограничение в 366 дней у них одни и те же (см.
// "Просмотр календаря — Backend" и "Графики динамики — Backend"). При ошибке
// сама пишет 400 и возвращает ok=false.
//
// Возвращаются голые календарные даты (как значения time.Time в UTC, но
// смысл у них — только год/месяц/день): в моменты времени их переводит
// потребитель — localDaysBounds в поясе клиента для /activities*, UTC для
// /events/stats.
func parseEventDateRange(w http.ResponseWriter, r *http.Request) (fromDate, toDate time.Time, ok bool) {
	fromStr := r.URL.Query().Get("from")
	if fromStr == "" {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Отсутствует обязательный параметр from")
		return time.Time{}, time.Time{}, false
	}

	toStr := r.URL.Query().Get("to")
	if toStr == "" {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Отсутствует обязательный параметр to")
		return time.Time{}, time.Time{}, false
	}

	fromDate, err := time.Parse("2006-01-02", fromStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный формат даты from (ожидается YYYY-MM-DD)")
		return time.Time{}, time.Time{}, false
	}

	toDate, err = time.Parse("2006-01-02", toStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный формат даты to (ожидается YYYY-MM-DD)")
		return time.Time{}, time.Time{}, false
	}

	if toDate.Before(fromDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметр from не может быть позже to")
		return time.Time{}, time.Time{}, false
	}

	if toDate.Sub(fromDate) > maxActivitiesRange {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Диапазон дат не должен превышать 366 дней")
		return time.Time{}, time.Time{}, false
	}

	return fromDate, toDate, true
}

// parseRequiredPetIDParam разбирает обязательный query-параметр pet_id —
// общий код для GET /activities и GET /events/stats.
func parseRequiredPetIDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	petIDStr := r.URL.Query().Get("pet_id")
	if petIDStr == "" {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Отсутствует обязательный параметр pet_id")
		return uuid.Nil, false
	}

	petID, err := uuid.Parse(petIDStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный формат pet_id")
		return uuid.Nil, false
	}

	return petID, true
}

// GetActivitiesHandler обрабатывает GET /activities
func GetActivitiesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}

	fromDate, toDate, ok := parseEventDateRange(w, r)
	if !ok {
		return
	}

	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	petID, ok := parseRequiredPetIDParam(w, r)
	if !ok {
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// Питомец должен существовать, не быть удалён и быть доступен пользователю
	// с любой ролью (владение или выданный доступ).
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}

	petName, err := database.GetPetNameByID(petID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения имени питомца")
		return
	}

	start, end := localDaysBounds(fromDate, toDate, loc)
	fromDay, toDayEnd := utcDaysBounds(fromDate, toDate)
	eventsDB, err := database.GetEventsByPetIDAndDateRange(petID, userID, start, end, fromDay, toDayEnd)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения событий")
		return
	}
	authors, err := eventAuthors(userID, eventsDB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения авторов событий")
		return
	}

	eventIDs := make([]uuid.UUID, len(eventsDB))
	for i, eventFull := range eventsDB {
		eventIDs[i] = eventFull.Event.ID
	}
	filesCounts, err := database.CountFilesForOwners(eventFileOwnerType, eventIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения количества файлов событий")
		return
	}

	eventsByDay := make(map[string][]models.ActivityEvent)
	for i, eventFull := range eventsDB {
		eventDB := eventFull.Event
		// Календарный день события для группировки — его день в часовом
		// поясе клиента tz, а не в location, в которой драйвер вернул
		// time.Time (см. "Просмотр календаря — Backend"). Сам момент
		// времени в ответе по-прежнему отдаётся в UTC.
		eventDate := eventDB.Date.UTC()
		dateStr := eventDayKey(eventDB, loc)
		var notes *string
		if eventDB.Notes.Valid {
			notes = new(string)
			*notes = eventDB.Notes.String
		}
		activityEvent := models.ActivityEvent{
			ID:         eventDB.ID.String(),
			Date:       eventDate.Format(time.RFC3339),
			Type:       eventDB.Type,
			Notes:      notes,
			Value:      eventDB.Value,
			FilesCount: filesCounts[eventDB.ID],
			Pets:       database.EventPetRefs(eventFull.Pets),
			Author:     authors[i],
			HasTime:    hasTimeFalsePtr(eventDB.HasTime),
		}
		eventsByDay[dateStr] = append(eventsByDay[dateStr], activityEvent)
	}

	var items []models.ActivityDay
	currentDate := fromDate
	for currentDate.Before(toDate.AddDate(0, 0, 1)) {
		dateStr := currentDate.Format("2006-01-02")
		events, exists := eventsByDay[dateStr]
		if !exists {
			events = []models.ActivityEvent{}
		}
		items = append(items, models.ActivityDay{
			Date:   dateStr,
			Events: events,
		})
		currentDate = currentDate.AddDate(0, 0, 1)
	}

	response := models.ActivitiesResponse{
		PetName: petName,
		Items:   items,
	}

	writeJSON(w, http.StatusOK, response)
}

// PetEventItem - одно событие в ответе GET /pet/{id}/events (GetEventResponse).
type PetEventItem struct {
	ID         string          `json:"id"`
	Date       string          `json:"date"`
	Type       string          `json:"type"`
	Notes      *string         `json:"notes,omitempty"`
	Value      json.RawMessage `json:"value"`
	FilesCount int             `json:"files_count"`
	// Pets — видимые питомцы события (запись общая у нескольких питомцев).
	Pets []models.EventPetRef `json:"pets"`
	// Author — автор события; null, если питомцем пользуется один человек.
	Author *models.EventAuthor `json:"author"`
	// HasTime отдаётся только как false у события без времени.
	HasTime *bool `json:"has_time,omitempty"`
	// MedicationID — лекарство, с которым связано событие.
	MedicationID *string `json:"medication_id"`
}

// PetEventTypeCountItem - элемент available_filters.types.
type PetEventTypeCountItem struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

// PetEventsAvailableFiltersItem - блок available_filters ответа
// GET /pet/{id}/events.
type PetEventsAvailableFiltersItem struct {
	Total        int                     `json:"total"`
	Types        []PetEventTypeCountItem `json:"types"`
	DistinctDays int                     `json:"distinct_days"`
}

// PetEventsResponse - тело ответа GET /pet/{id}/events. AvailableFilters
// заполнен только при offset=0.
type PetEventsResponse struct {
	Items            []PetEventItem                 `json:"items"`
	Total            int                            `json:"total"`
	AvailableFilters *PetEventsAvailableFiltersItem `json:"available_filters,omitempty"`
}

const (
	defaultPetEventsLimit = 50
	maxPetEventsLimit     = 200
)

// parsePetEventsPaging разбирает query-параметры limit/offset для
// GET /pet/{id}/events. limit по умолчанию 50, молча ограничивается 200;
// offset по умолчанию 0. Если значение передано, но не парсится как целое
// число или отрицательно — возвращает ok=false (сервер должен ответить 400).
func parsePetEventsPaging(r *http.Request) (limit, offset int, ok bool) {
	limit = defaultPetEventsLimit
	offset = 0

	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return 0, 0, false
		}
		limit = v
	}
	if limit > maxPetEventsLimit {
		limit = maxPetEventsLimit
	}

	if raw := r.URL.Query().Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return 0, 0, false
		}
		offset = v
	}

	return limit, offset, true
}

// parsePetEventsFilter разбирает фильтры GET /pet/{id}/events: search,
// types (CSV типов события), from/to (YYYY-MM-DD включительно) и tz (имя
// IANA; обязателен при from/to). Календарные границы переводятся в моменты
// времени в поясе tz. Возвращает также имя пояса для available_filters
// ("UTC", если tz не передан). При ошибке сама пишет 400 и возвращает ok=false.
func parsePetEventsFilter(w http.ResponseWriter, r *http.Request) (filter database.PetEventsFilter, tzName string, ok bool) {
	query := r.URL.Query()
	filter.Search = query.Get("search")

	seenTypes := make(map[string]bool)
	for _, raw := range strings.Split(query.Get("types"), ",") {
		eventType := strings.TrimSpace(raw)
		if eventType == "" {
			continue
		}
		if !eventreg.IsValidType(eventType) {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Неизвестный тип события в параметре types: "+eventType)
			return filter, "", false
		}
		if !seenTypes[eventType] {
			seenTypes[eventType] = true
			filter.Types = append(filter.Types, eventType)
		}
	}

	if raw := query.Get("medication_id"); raw != "" {
		medicationID, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат medication_id")
			return filter, "", false
		}
		filter.MedicationID = uuid.NullUUID{UUID: medicationID, Valid: true}
	}

	var fromDate, toDate *time.Time
	for _, param := range []struct {
		name   string
		target **time.Time
	}{{"from", &fromDate}, {"to", &toDate}} {
		raw := query.Get(param.name)
		if raw == "" {
			continue
		}
		parsed, err := time.Parse("2006-01-02", raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат даты "+param.name+" (ожидается YYYY-MM-DD)")
			return filter, "", false
		}
		*param.target = &parsed
	}
	if fromDate != nil && toDate != nil && fromDate.After(*toDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметр from не может быть позже to")
		return filter, "", false
	}

	tzName = "UTC"
	tzRaw := query.Get("tz")
	if tzRaw != "" || fromDate != nil || toDate != nil {
		loc, locOK := parseTimeZoneParam(w, r)
		if !locOK {
			return filter, "", false
		}
		tzName = loc.String()
		if fromDate != nil {
			start, _ := localDaysBounds(*fromDate, *fromDate, loc)
			filter.From = &start
			fromDay, _ := utcDaysBounds(*fromDate, *fromDate)
			filter.FromDay = &fromDay
		}
		if toDate != nil {
			_, end := localDaysBounds(*toDate, *toDate, loc)
			filter.To = &end
			_, toDayEnd := utcDaysBounds(*toDate, *toDate)
			filter.ToDay = &toDayEnd
		}
	}

	return filter, tzName, true
}

// GET /pet/{id}/events возвращает плоский список событий питомца (сортировка
// date_time DESC, пагинация limit/offset, фильтры search, types и from/to/tz
// по «И») вместе с total — общим количеством подходящих под все фильтры
// событий без учёта limit/offset. При offset=0 добавляет блок
// available_filters — агрегаты по всем событиям питомца без учёта фильтров.
// Используется превью-блоком событий на карточке питомца и экраном полного
// списка событий с бесконечной пагинацией, поиском и фильтрами.
func GetPetEventsHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	limit, offset, ok := parsePetEventsPaging(r)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметры limit/offset должны быть неотрицательными целыми числами")
		return
	}

	filter, tzName, ok := parsePetEventsFilter(w, r)
	if !ok {
		return
	}

	// Питомец должен существовать, не быть удалён (deleted_at IS NULL) и быть
	// доступен userID (владение или выданный доступ) — то же условие, что и в
	// GET /pet/{id}. Иначе события мягко удалённого/чужого/несуществующего
	// питомца "утекают".
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}

	eventsDB, err := database.GetEventsByPetID(petID, userID, limit, offset, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения событий")
		return
	}

	total, err := database.CountEventsByPetID(petID, userID, filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения количества событий")
		return
	}

	authors, err := eventAuthors(userID, eventsDB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения авторов событий")
		return
	}

	eventIDs := make([]uuid.UUID, len(eventsDB))
	for i, eventFull := range eventsDB {
		eventIDs[i] = eventFull.Event.ID
	}
	filesCounts, err := database.CountFilesForOwners(eventFileOwnerType, eventIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения количества файлов событий")
		return
	}

	items := make([]PetEventItem, 0, len(eventsDB))
	for i, eventFull := range eventsDB {
		eventDB := eventFull.Event
		var notes *string
		if eventDB.Notes.Valid {
			notes = &eventDB.Notes.String
		}
		items = append(items, PetEventItem{
			ID:           eventDB.ID.String(),
			Date:         eventDB.Date.Format(time.RFC3339),
			Type:         eventDB.Type,
			Notes:        notes,
			Value:        eventDB.Value,
			FilesCount:   filesCounts[eventDB.ID],
			Pets:         database.EventPetRefs(eventFull.Pets),
			Author:       authors[i],
			HasTime:      hasTimeFalsePtr(eventDB.HasTime),
			MedicationID: nullUUIDString(eventDB.MedicationID),
		})
	}

	response := PetEventsResponse{Items: items, Total: total}
	if offset == 0 {
		available, err := database.GetPetEventsAvailableFilters(petID, userID, tzName)
		if err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения доступных фильтров событий")
			return
		}
		types := make([]PetEventTypeCountItem, 0, len(available.Types))
		for _, t := range available.Types {
			types = append(types, PetEventTypeCountItem{Type: t.Type, Count: t.Count})
		}
		response.AvailableFilters = &PetEventsAvailableFiltersItem{
			Total:        available.Total,
			Types:        types,
			DistinctDays: available.DistinctDays,
		}
	}

	writeJSON(w, http.StatusOK, response)
}

// EventIDResponseHandler обрабатывает /events/{id}: получение, частичное
// обновление (PATCH) и удаление события.
func EventIDResponseHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		GetEventHandler(w, r)
	case http.MethodPatch:
		UpdateEventHandler(w, r)
	case http.MethodDelete:
		DeleteEventHandler(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// DELETE /events/{id}
func DeleteEventHandler(w http.ResponseWriter, r *http.Request) {
	eventID, err := parseEventIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный ID события")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// Удаление не требует видимых питомцев: событие, чьи питомцы мягко
	// удалены, можно очистить из истории. Видимые питомцы требуют роли owner
	// или full: у view событие видно, но удалять его нельзя (403).
	if _, ok := resolveAccessibleEvent(w, eventID, userID, true, true); !ok {
		return
	}

	if err := database.DeleteEvent(eventID); err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Событие не найдено")
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка удаления события")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// GET /events/{id}
func GetEventHandler(w http.ResponseWriter, r *http.Request) {
	eventID, err := parseEventIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный ID события")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	eventFull, ok := resolveAccessibleEvent(w, eventID, userID, false, false)
	if !ok {
		return
	}

	writeEventResponse(w, r, userID, http.StatusOK, eventFull)
}

// POST /events
func CreateEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.CreateEventRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}

	if req.HasTime != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле has_time не принимается")
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}

	if len(req.PetIDs) == 0 || req.Date == "" || req.Type == "" || len(req.Value) == 0 {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Обязательные поля не заполнены")
		return
	}

	if !eventreg.IsValidType(req.Type) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение type")
		return
	}
	if eventreg.IsSystemType(req.Type) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Тип "+req.Type+" создаётся только системным флоу")
		return
	}

	parsedDate, err := parseEventDate(req.Date)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат даты")
		return
	}

	if msg := validateEventValue(req.Type, req.Value); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	if !validateNotesLength(req.Notes) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле notes не должно превышать 500 символов")
		return
	}

	if msg := validateFactDate(parsedDate); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	petIDs, msg := parsePetIDs(req.PetIDs)
	if msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	pets, err := resolvePetSet(database.DB, userID, petIDs, false)
	if err != nil {
		writeReminderTxError(w, err, "Ошибка получения питомца")
		return
	}

	if msg := validateEventForPets(req.Type, req.Value, pets); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	if idempotencyKey != "" {
		if existing, err := database.GetEventByUserIDAndIdempotencyKey(userID, idempotencyKey); err == nil {
			writeEventResponse(w, r, userID, http.StatusCreated, existing)
			return
		} else if err != sql.ErrNoRows {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
			return
		}
	}

	fields := req.Fields()
	fields.MedicationID, err = resolveEventMedication(database.DB, req.MedicationID, req.Type, req.Value, petIDs)
	if err != nil {
		writeReminderTxError(w, err, "Ошибка проверки лекарства события")
		return
	}

	eventID, err := database.InsertEvent(userID, petIDs, fields, idempotencyKey)
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) {
			// Гонка параллельных запросов с одним и тем же idempotency key —
			// событие уже вставлено конкурентным запросом, возвращаем его.
			existing, lookupErr := database.GetEventByUserIDAndIdempotencyKey(userID, idempotencyKey)
			if lookupErr != nil {
				writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка при создании события")
				return
			}
			writeEventResponse(w, r, userID, http.StatusCreated, existing)
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка при создании события")
		return
	}

	createdEvent, err := database.GetEventFullByID(eventID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Событие создано, но не удалось получить его данные")
		return
	}

	writeEventResponse(w, r, userID, http.StatusCreated, createdEvent)
}

// writeEventResponse строит EventResponse для одного события (POST /events,
// GET /events/{id}) и дополняет его полем `files` (см. «Файлы события —
// Backend», раздел «Чтение») перед отправкой ответа. Отдельной проверки
// владения для files не требуется — она уже выполнена при выборке самого
// события.
func writeEventResponse(w http.ResponseWriter, r *http.Request, viewerID string, status int, eventFull *database.EventFull) {
	response, ok := buildEventResponse(w, r, viewerID, eventFull)
	if !ok {
		return
	}
	writeJSON(w, status, response)
}

// buildEventResponse строит EventResponse события с полями `files` и `author`
// (автор показывается viewerID); при ошибке сама пишет 500 и возвращает
// ok=false.
func buildEventResponse(w http.ResponseWriter, r *http.Request, viewerID string, eventFull *database.EventFull) (models.EventResponse, bool) {
	response := eventResponseFromDB(eventFull)
	author, err := eventAuthor(viewerID, eventFull)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения автора события")
		return response, false
	}
	response.Author = author
	if !attachEventFiles(w, r, eventFull.Event.ID, &response) {
		return response, false
	}
	return response, true
}

// attachEventFiles заполняет поле Files ответа события подтверждёнными
// строками file (owner_type = event_file), в порядке position (см. «Файлы
// события — Backend», раздел «Чтение»). Files — всегда не-nil срез (может
// быть пустым), чтобы сериализоваться как `[]`, а не `null`.
func attachEventFiles(w http.ResponseWriter, r *http.Request, eventID uuid.UUID, response *models.EventResponse) bool {
	response.Files = []models.EventFileItem{}

	files, err := database.GetFilesForOwner(eventFileOwnerType, eventID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения файлов события")
		return false
	}
	items, err := presignFileItems(r, files)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на файл события")
		return false
	}
	response.Files = items
	return true
}

// presignFileItems превращает строки file в элементы `files` ответа с
// временными presigned-ссылками. Результат — всегда не-nil срез.
func presignFileItems(r *http.Request, files []models.FileDB) ([]models.EventFileItem, error) {
	items := make([]models.EventFileItem, 0, len(files))
	if len(files) == 0 {
		return items, nil
	}
	if storage == nil {
		return nil, fmt.Errorf("хранилище файлов не сконфигурировано")
	}
	for _, f := range files {
		url, err := storage.PresignGetURL(r.Context(), f.ObjectKey)
		if err != nil {
			return nil, err
		}
		var filename *string
		if f.Filename.Valid {
			filename = &f.Filename.String
		}
		items = append(items, models.EventFileItem{
			FileID:      f.ID.String(),
			URL:         url,
			ContentType: f.ContentType,
			Filename:    filename,
		})
	}
	return items, nil
}

func eventResponseFromDB(eventFull *database.EventFull) models.EventResponse {
	eventDB := eventFull.Event
	var notes *string
	if eventDB.Notes.Valid {
		notes = &eventDB.Notes.String
	}
	return models.EventResponse{
		ID:           eventDB.ID.String(),
		Date:         eventDB.Date.Format(time.RFC3339),
		Type:         eventDB.Type,
		Value:        eventDB.Value,
		Notes:        notes,
		Pets:         database.EventPetRefs(eventFull.Pets),
		HasTime:      eventDB.HasTime,
		MedicationID: nullUUIDString(eventDB.MedicationID),
	}
}

// PATCH /events/{id}
func UpdateEventHandler(w http.ResponseWriter, r *http.Request) {
	eventID, err := parseEventIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный ID события")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// Доступ к событию определяется его питомцами, а не автором (event.user_id):
	// событие должно быть видно пользователю, а изменять его можно при роли
	// owner или full у каждого видимого питомца (иначе 403). Событие без
	// видимых питомцев не существует для изменения.
	current, ok := resolveAccessibleEvent(w, eventID, userID, true, false)
	if !ok {
		return
	}
	eventDB := current.Event

	var req models.UpdateEventRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}

	if req.HasTime != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле has_time не принимается")
		return
	}

	if req.Date == nil && req.Type == nil && req.Notes == nil && req.Value == nil && req.PetIDs == nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Необходимо указать хотя бы одно поле для обновления")
		return
	}

	if req.Type != nil && req.Value == nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "При смене type поле value обязательно в этом же запросе")
		return
	}

	// Системный тип (vaccination): type и value записи через PATCH не
	// меняются, а перевести в него другую запись нельзя.
	if eventreg.IsSystemType(eventDB.Type) && (req.Type != nil || req.Value != nil) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Тип и значение события типа "+eventDB.Type+" меняются только через запись Ветпаспорта")
		return
	}
	if req.Type != nil && eventreg.IsSystemType(*req.Type) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Тип "+*req.Type+" создаётся только системным флоу")
		return
	}

	if !validateNotesLength(req.Notes) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле notes не должно превышать 500 символов")
		return
	}

	// Желаемый полный набор видимых питомцев: пустой набор, повторы и
	// потолок 10 — 400; чужой питомец — 404; мягко удалённый — 400.
	var desiredIDs []uuid.UUID
	finalPets := current.Pets
	if req.PetIDs != nil {
		ids, msg := parsePetIDs(*req.PetIDs)
		if msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		desiredIDs = ids
		finalPets, err = resolvePetSet(database.DB, userID, ids, false)
		if err != nil {
			writeReminderTxError(w, err, "Ошибка получения питомца")
			return
		}
	}

	if req.Type != nil && !eventreg.IsValidType(*req.Type) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение type")
		return
	}

	effectiveType := eventDB.Type
	if req.Type != nil {
		effectiveType = *req.Type
	}
	effectiveValue := eventDB.Value
	if req.Value != nil {
		effectiveValue = *req.Value
		if msg := validateEventValue(effectiveType, effectiveValue); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
	}

	// Тип и значение проверяются по итоговому набору питомцев — в том числе
	// сохранённые, если запрос лишь привязывает нового питомца. Отвязка набор
	// только сужает и сохранённые данные не нарушает.
	if req.Type != nil || req.Value != nil || hasNewPets(current.Pets, finalPets) {
		if msg := validateEventForPets(effectiveType, effectiveValue, finalPets); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
	}

	var dateTime *time.Time
	if req.Date != nil {
		parsedDate, err := parseEventDate(*req.Date)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат даты")
			return
		}
		dateTime = &parsedDate
	}

	// Дата факта проверяется только если она есть в запросе — иначе уже
	// сохранённая дата не пересматривается только из-за изменения других
	// полей (type/value/notes/pet_ids), см. «Редактирование события —
	// Backend».
	if dateTime != nil {
		var msg string
		if eventDB.HasTime {
			msg = validateFactDate(*dateTime)
		} else {
			msg = validateFactCalendarDate(*dateTime)
		}
		if msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
	}

	// Поля и связи с питомцами применяются атомарно: либо изменено всё, либо
	// ничего.
	err = database.RunInTx(func(tx *sql.Tx) error {
		if _, err := database.GetEventForWriteWith(tx, eventID, userID, true, false); err != nil {
			return err
		}
		if err := database.UpdateEventWith(tx, eventID, dateTime, req.Type, req.Notes, req.Value); err != nil {
			return err
		}
		if desiredIDs != nil {
			if err := database.SyncEventPetsWith(tx, eventID, desiredIDs); err != nil {
				return err
			}
		}
		// Связь с лекарством сохраняется, пока тип, категория и питомцы
		// события её допускают; изменения прочих полей её не пересматривают.
		if req.Type == nil && req.Value == nil && desiredIDs == nil {
			return nil
		}
		return dropDisallowedEventMedication(tx, eventDB, effectiveType, effectiveValue, petIDsOf(finalPets))
	})
	if err != nil {
		writeReminderTxError(w, err, "Ошибка при обновлении события")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
