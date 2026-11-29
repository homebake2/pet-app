// Визиты к ветеринару: список, создание, редактирование, отметка «состоялся»,
// удаление. Состоявшийся визит имеет факт type=vet_visit в календаре; у
// запланированного — напоминания (см. vet_visit_reminders.go). Каждая операция
// — одна транзакция БД.
package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const vetVisitNotFoundMessage = "Визит не найден"

// vetVisitWriter — общий контекст одной операции записи визита.
type vetVisitWriter struct {
	tx     *sql.Tx
	userID string
	loc    *time.Location
	tz     string
	now    time.Time
	// orphanKeys — объекты S3 без ссылок; удаляются после фиксации.
	orphanKeys []string
}

// ---------------------------------------------------------------------------
// Проверка запросов.
// ---------------------------------------------------------------------------

// parseVisitTime разбирает необязательное время визита: пустое значение — не
// указано, секунды отбрасываются.
func parseVisitTime(s *string) (sql.NullString, bool) {
	if s == nil || *s == "" {
		return sql.NullString{}, true
	}
	if !isValidTimeOfDay(*s) {
		return sql.NullString{}, false
	}
	return database.TimeOfDayHHMM(s), true
}

func validateVetVisitCost(cost *float64) string {
	if cost != nil && (*cost < 0 || *cost > models.VetVisitMaxCost) {
		return "Поле cost должно быть в диапазоне 0–10000000"
	}
	return ""
}

// roundCost округляет стоимость до копеек (точность хранения).
func roundCost(cost float64) float64 {
	return math.Round(cost*100) / 100
}

// validateCreateVetVisitRequest проверяет поля самого визита; общая часть
// создания и переноса локальных данных.
func validateCreateVetVisitRequest(req models.CreateVetVisitRequest) string {
	if !isValidDateOnly(req.VisitDate) {
		return "Некорректный формат visit_date, ожидается YYYY-MM-DD"
	}
	if _, ok := parseVisitTime(req.VisitTime); !ok {
		return "Некорректный формат visit_time, ожидается HH:MM[:SS]"
	}
	if !isRequiredText(req.Reason, models.VetVisitReasonMaxLen) {
		return "Некорректное значение reason"
	}
	if exceedsLen(req.Clinic, models.VetVisitClinicMaxLen) {
		return "Поле clinic превышает допустимую длину"
	}
	if exceedsLen(req.Note, models.VetVisitNoteMaxLen) {
		return "Поле note превышает допустимую длину"
	}
	return validateVetVisitCost(req.Cost)
}

// parsedFollowUp — проверенный по формату повторный приём.
type parsedFollowUp struct {
	moment    visitMoment
	reminders []visitReminder
}

func parseFollowUp(followUp *models.VetVisitFollowUp) (*parsedFollowUp, string) {
	if followUp == nil {
		return nil, ""
	}
	date, err := parseDateOnly(followUp.VisitDate)
	if err != nil {
		return nil, "Некорректный формат follow_up.visit_date, ожидается YYYY-MM-DD"
	}
	timeOfDay, ok := parseVisitTime(followUp.VisitTime)
	if !ok {
		return nil, "Некорректный формат follow_up.visit_time, ожидается HH:MM[:SS]"
	}
	reminders, msg := parseVisitReminders(followUp.Reminders, false)
	if msg != "" {
		return nil, msg
	}
	return &parsedFollowUp{moment: visitMoment{date: date, timeOfDay: timeOfDay}, reminders: reminders}, ""
}

func validateNewDisease(newDisease *models.VetVisitNewDisease) string {
	if newDisease != nil && !isRequiredText(newDisease.Name, models.DiseaseNameMaxLen) {
		return "Некорректное значение new_disease.name"
	}
	return ""
}

// ---------------------------------------------------------------------------
// Факт, состояние, новая болезнь, повторный приём.
// ---------------------------------------------------------------------------

// vetVisitFactValue — value факта визита.
func vetVisitFactValue(reason string, clinic sql.NullString) (json.RawMessage, error) {
	return json.Marshal(struct {
		Reason string `json:"reason"`
		Clinic string `json:"clinic,omitempty"`
	}{Reason: reason, Clinic: clinic.String})
}

// vetVisitFactDate — дата факта: момент визита в поясе loc, а без времени —
// календарная дата как полночь UTC (has_time = false).
func vetVisitFactDate(moment visitMoment, loc *time.Location) (date time.Time, hasTime bool) {
	if !moment.timeOfDay.Valid {
		return moment.date, false
	}
	return localMoment(moment.date, moment.timeOfDay.String, loc).UTC(), true
}

func (w *vetVisitWriter) createFact(petID uuid.UUID, moment visitMoment, reason string, clinic sql.NullString) (uuid.UUID, error) {
	value, err := vetVisitFactValue(reason, clinic)
	if err != nil {
		return uuid.Nil, err
	}
	date, hasTime := vetVisitFactDate(moment, w.loc)
	return database.InsertEventWith(w.tx, w.userID, []uuid.UUID{petID}, models.EventFields{
		Date:     eventDateString(date),
		Type:     "vet_visit",
		Value:    value,
		DateOnly: !hasTime,
	}, "")
}

// complete отмечает визит состоявшимся: completed_at, факт и жёсткое удаление
// всех напоминаний визита. Возвращает id факта.
func (w *vetVisitWriter) complete(visit models.VetVisitDB) (uuid.UUID, error) {
	eventID, err := w.createFact(visit.PetID, visitMomentOf(visit), visit.Reason, visit.Clinic)
	if err != nil {
		return uuid.Nil, err
	}
	if err := database.UpdateVetVisitWith(w.tx, visit.ID, database.VetVisitUpdate{
		CompletedAt: &sql.NullTime{Time: w.now, Valid: true},
		EventID:     &uuid.NullUUID{UUID: eventID, Valid: true},
	}); err != nil {
		return uuid.Nil, err
	}
	plans, err := database.ListVetVisitPlansWith(w.tx, []uuid.UUID{visit.ID}, true)
	if err != nil {
		return uuid.Nil, err
	}
	return eventID, w.deletePlans(plans)
}

// deleteFact мягко удаляет факт визита, если он ещё не удалён.
func (w *vetVisitWriter) deleteFact(eventID uuid.NullUUID) error {
	if !eventID.Valid {
		return nil
	}
	err := database.DeleteEventWith(w.tx, eventID.UUID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// uncomplete возвращает состоявшийся визит в запланированные (перенос в
// будущее).
func (w *vetVisitWriter) uncomplete(visit models.VetVisitDB) error {
	if err := database.UpdateVetVisitWith(w.tx, visit.ID, database.VetVisitUpdate{
		CompletedAt: &sql.NullTime{},
		EventID:     &uuid.NullUUID{},
	}); err != nil {
		return err
	}
	return w.deleteFact(visit.EventID)
}

// syncFact приводит факт состоявшегося визита в соответствие с записью.
// momentChanged — изменились дата или время: тогда обновляется и дата факта,
// а удалённый из календаря факт создаётся заново.
func (w *vetVisitWriter) syncFact(visit models.VetVisitDB, momentChanged bool) error {
	exists := false
	if visit.EventID.Valid {
		_, err := database.GetEventByIDForUpdateWith(w.tx, visit.EventID.UUID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		exists = err == nil
	}
	if !exists {
		if !momentChanged {
			return nil
		}
		eventID, err := w.createFact(visit.PetID, visitMomentOf(visit), visit.Reason, visit.Clinic)
		if err != nil {
			return err
		}
		return database.UpdateVetVisitWith(w.tx, visit.ID, database.VetVisitUpdate{EventID: &uuid.NullUUID{UUID: eventID, Valid: true}})
	}

	value, err := vetVisitFactValue(visit.Reason, visit.Clinic)
	if err != nil {
		return err
	}
	var datePtr *time.Time
	if momentChanged {
		date, hasTime := vetVisitFactDate(visitMomentOf(visit), w.loc)
		datePtr = &date
		if err := database.UpdateEventHasTimeWith(w.tx, visit.EventID.UUID, hasTime); err != nil {
			return err
		}
	}
	raw := json.RawMessage(value)
	return database.UpdateEventWith(w.tx, visit.EventID.UUID, datePtr, nil, nil, &raw)
}

// createNewDisease создаёт болезнь, заводимую вместе с визитом: active, дата
// диагноза — дата визита. Для визита с датой позже сегодняшней — 400.
func (w *vetVisitWriter) createNewDisease(petID uuid.UUID, name string, visitDate time.Time) (uuid.UUID, error) {
	if visitDate.After(calendarDateOf(w.now, w.loc)) {
		return uuid.Nil, visitBadRequest("Новую болезнь нельзя добавить к визиту с датой в будущем")
	}
	return insertDiseaseWithHistory(w.tx, database.DiseaseInsert{
		PetID:         petID,
		UserID:        w.userID,
		Name:          name,
		DiagnosedDate: visitDate,
		Status:        models.DiseaseStatusActive,
	}, visitDate)
}

// create вставляет визит со связями и напоминаниями. Визит с наступившим
// моментом сразу состоявшийся — тогда напоминания недопустимы.
func (w *vetVisitWriter) create(insert database.VetVisitInsert, links visitLinks, reminders []visitReminder) (uuid.UUID, error) {
	moment := visitMoment{date: insert.VisitDate, timeOfDay: insert.VisitTime}
	reached := moment.reached(w.loc, w.now)
	if reached {
		if len(reminders) > 0 {
			return uuid.Nil, visitBadRequest("Напоминания задаются только у запланированного визита")
		}
		eventID, err := w.createFact(insert.PetID, moment, insert.Reason, insert.Clinic)
		if err != nil {
			return uuid.Nil, err
		}
		insert.CompletedAt = sql.NullTime{Time: w.now, Valid: true}
		insert.EventID = uuid.NullUUID{UUID: eventID, Valid: true}
	}
	id, err := database.InsertVetVisitWith(w.tx, insert)
	if err != nil {
		return uuid.Nil, err
	}
	if err := database.VetVisitDiseaseLinks.InsertWith(w.tx, id, links.diseases); err != nil {
		return uuid.Nil, err
	}
	if err := database.VetVisitAllergyLinks.InsertWith(w.tx, id, links.allergies); err != nil {
		return uuid.Nil, err
	}
	return id, w.createReminders(insert.PetID, id, insert.Reason, moment, reminders)
}

// followUp создаёт повторный приём визита original: тот же питомец, причина,
// клиника и болезни. Повторная отправка запроса второй визит не создаёт.
func (w *vetVisitWriter) followUp(original models.VetVisitDB, followUp *parsedFollowUp) error {
	if followUp == nil {
		return nil
	}
	if followUp.moment.orderKey() <= visitMomentOf(original).orderKey() {
		return visitBadRequest("Повторный приём должен быть позже исходного визита")
	}
	exists, err := database.HasFollowUpWith(w.tx, original.ID, followUp.moment.date, followUp.moment.timeOfDay)
	if err != nil || exists {
		return err
	}
	links, err := database.VetVisitDiseaseLinks.VisibleWith(w.tx, []uuid.UUID{original.ID})
	if err != nil {
		return err
	}
	allergies, err := database.VetVisitAllergyLinks.VisibleWith(w.tx, []uuid.UUID{original.ID})
	if err != nil {
		return err
	}
	_, err = w.create(database.VetVisitInsert{
		PetID:           original.PetID,
		UserID:          w.userID,
		VisitDate:       followUp.moment.date,
		VisitTime:       followUp.moment.timeOfDay,
		Reason:          original.Reason,
		Clinic:          original.Clinic,
		PreviousVisitID: uuid.NullUUID{UUID: original.ID, Valid: true},
	}, visitLinks{diseases: links[original.ID], allergies: allergies[original.ID]}, followUp.reminders)
	return err
}

// ---------------------------------------------------------------------------
// Ответы.
// ---------------------------------------------------------------------------

func vetVisitResponseFromDB(v models.VetVisitDB, links visitLinks, reminders []models.VetVisitReminder, filesCount int) models.VetVisitResponse {
	if reminders == nil {
		reminders = []models.VetVisitReminder{}
	}
	resp := models.VetVisitResponse{
		ID:              v.ID.String(),
		PetID:           v.PetID.String(),
		VisitDate:       v.VisitDate.Format("2006-01-02"),
		Reason:          v.Reason,
		DiseaseIDs:      uuidStrings(links.diseases),
		AllergyIDs:      uuidStrings(links.allergies),
		PreviousVisitID: nullUUIDString(v.PreviousVisitID),
		EventID:         nullUUIDString(v.VisibleEventID),
		Reminders:       reminders,
		FilesCount:      filesCount,
	}
	if v.VisitTime.Valid {
		resp.VisitTime = &v.VisitTime.String
	}
	if v.Clinic.Valid {
		resp.Clinic = &v.Clinic.String
	}
	if v.Cost.Valid {
		resp.Cost = &v.Cost.Float64
	}
	if v.Note.Valid {
		resp.Note = &v.Note.String
	}
	if v.CompletedAt.Valid {
		s := v.CompletedAt.Time.UTC().Format(time.RFC3339)
		resp.CompletedAt = &s
	}
	return resp
}

// vetVisitResponses строит ответы визитов одного питомца.
func vetVisitResponses(userID string, petID uuid.UUID, items []models.VetVisitDB) ([]models.VetVisitResponse, error) {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	filesCounts, err := database.CountFilesForOwners(vetVisitFileOwnerType, ids)
	if err != nil {
		return nil, err
	}
	authors, err := vetPassportAuthors(userID, database.VetVisitTable, petID, ids)
	if err != nil {
		return nil, err
	}
	links, err := database.VetVisitDiseaseLinks.VisibleWith(database.DB, ids)
	if err != nil {
		return nil, err
	}
	allergies, err := database.VetVisitAllergyLinks.VisibleWith(database.DB, ids)
	if err != nil {
		return nil, err
	}
	plans, err := database.ListVetVisitPlansWith(database.DB, ids, false)
	if err != nil {
		return nil, err
	}
	reminders := groupVetVisitReminders(plans)
	responses := make([]models.VetVisitResponse, 0, len(items))
	for _, it := range items {
		item := vetVisitResponseFromDB(it, visitLinks{diseases: links[it.ID], allergies: allergies[it.ID]}, reminders[it.ID], filesCounts[it.ID])
		item.Author = authors[it.ID]
		responses = append(responses, item)
	}
	return responses, nil
}

// ---------------------------------------------------------------------------
// Обработчики.
// ---------------------------------------------------------------------------

func GetPetVetVisitsHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset, ok := parsePetEventsPaging(r)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметры limit/offset должны быть неотрицательными целыми числами")
		return
	}
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}
	items, err := database.GetVetVisitsByPetID(petID, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения визитов")
		return
	}
	responses, err := vetVisitResponses(userID, petID, items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения визитов")
		return
	}
	writeJSON(w, http.StatusOK, models.VetVisitListResponse{Items: responses})
}

func CreateVetVisitHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req models.CreateVetVisitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}
	bad := func(msg string) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
	}
	if msg := validateCreateVetVisitRequest(req); msg != "" {
		bad(msg)
		return
	}
	diseaseIDs, msg := diseaseLinkKind.parseIDs(req.DiseaseIDs)
	if msg != "" {
		bad(msg)
		return
	}
	allergyIDs, msg := allergyLinkKind.parseIDs(req.AllergyIDs)
	if msg != "" {
		bad(msg)
		return
	}
	if msg := validateNewDisease(req.NewDisease); msg != "" {
		bad(msg)
		return
	}
	if req.NewDisease != nil && len(diseaseIDs) >= models.VetPassportMaxDiseaseLinks {
		bad(tooManyDiseasesMessage)
		return
	}
	reminders, msg := parseVisitReminders(req.Reminders, false)
	if msg != "" {
		bad(msg)
		return
	}
	followUp, msg := parseFollowUp(req.FollowUp)
	if msg != "" {
		bad(msg)
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	if !resolvePetForVetPassportCreate(w, petID, userID) {
		return
	}
	if replayVetPassportCreate(w, database.VetVisitTable, petID, idempotencyKey) {
		return
	}

	var newID uuid.UUID
	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		writer := &vetVisitWriter{tx: tx, userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}
		if err := diseaseLinkKind.ensureOfPet(tx, petID, diseaseIDs); err != nil {
			return err
		}
		if err := allergyLinkKind.ensureOfPet(tx, petID, allergyIDs); err != nil {
			return err
		}
		insert, err := database.VetVisitInsertFromRequest(petID, userID, req)
		if err != nil {
			return err
		}
		if insert.Cost.Valid {
			insert.Cost.Float64 = roundCost(insert.Cost.Float64)
		}
		insert.IdempotencyKey = idempotencyKey
		links := diseaseIDs
		if req.NewDisease != nil {
			diseaseID, err := writer.createNewDisease(petID, req.NewDisease.Name, insert.VisitDate)
			if err != nil {
				return err
			}
			links = append(links, diseaseID)
		}
		newID, err = writer.create(insert, visitLinks{diseases: links, allergies: allergyIDs}, reminders)
		if err != nil {
			return err
		}
		if followUp == nil {
			return nil
		}
		visit, err := database.GetVetVisitByIDWith(tx, newID, false)
		if err != nil {
			return err
		}
		if err := writer.followUp(*visit, followUp); err != nil {
			return err
		}
		orphanKeys = writer.orphanKeys
		return nil
	})
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) && replayVetPassportCreate(w, database.VetVisitTable, petID, idempotencyKey) {
			return
		}
		writeVetPassportTxError(w, err, vetVisitNotFoundMessage, "Не удалось создать визит")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	writeJSON(w, http.StatusCreated, models.IDResponse{ID: newID.String()})
}

// VetVisitByIDHandler обрабатывает /vet-visits/{id} (GET/PATCH/DELETE) и
// POST /vet-visits/{id}/complete.
func VetVisitByIDHandler(w http.ResponseWriter, r *http.Request) {
	segments := pathSegments(r, "/vet-visits/")
	id, err := parseIDFromPath(r, "/vet-visits/")
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id визита")
		return
	}
	if len(segments) > 1 {
		if len(segments) != 2 || segments[1] != "complete" {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Не найдено")
			return
		}
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		CompleteVetVisitHandler(w, r, id)
		return
	}
	switch r.Method {
	case http.MethodGet:
		GetVetVisitHandler(w, r, id)
	case http.MethodPatch:
		UpdateVetVisitHandler(w, r, id)
	case http.MethodDelete:
		DeleteVetVisitHandler(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// resolveWritableVetVisit находит визит и проверяет право записи.
func resolveWritableVetVisit(w http.ResponseWriter, id uuid.UUID, userID string) bool {
	visit, err := database.GetVetVisitByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, vetVisitNotFoundMessage, "Ошибка получения визита")
		return false
	}
	return resolvePetChildAccess(w, visit.PetID, userID, petNeedWrite, vetVisitNotFoundMessage)
}

// vetVisitPatch — проверенный по формату запрос редактирования визита.
type vetVisitPatch struct {
	req        models.UpdateVetVisitRequest
	date       *time.Time
	timeOfDay  *sql.NullString
	diseaseIDs []uuid.UUID
	allergyIDs []uuid.UUID
	reminders  []visitReminder
	followUp   *parsedFollowUp
}

// visitLinks — связанные с визитом болезни и аллергии.
type visitLinks struct {
	diseases  []uuid.UUID
	allergies []uuid.UUID
}

func parseVetVisitPatch(req models.UpdateVetVisitRequest) (vetVisitPatch, string) {
	patch := vetVisitPatch{req: req}
	if req.VisitDate != nil {
		date, err := parseDateOnly(*req.VisitDate)
		if err != nil {
			return patch, "Некорректный формат visit_date, ожидается YYYY-MM-DD"
		}
		patch.date = &date
	}
	if req.VisitTime != nil {
		timeOfDay, ok := parseVisitTime(req.VisitTime)
		if !ok {
			return patch, "Некорректный формат visit_time, ожидается HH:MM[:SS]"
		}
		patch.timeOfDay = &timeOfDay
	}
	if req.Reason != nil && !isRequiredText(*req.Reason, models.VetVisitReasonMaxLen) {
		return patch, "Некорректное значение reason"
	}
	if exceedsLen(req.Clinic, models.VetVisitClinicMaxLen) {
		return patch, "Поле clinic превышает допустимую длину"
	}
	if exceedsLen(req.Note, models.VetVisitNoteMaxLen) {
		return patch, "Поле note превышает допустимую длину"
	}
	if msg := validateVetVisitCost(req.Cost.Value); msg != "" {
		return patch, msg
	}
	if req.DiseaseIDs != nil {
		ids, msg := diseaseLinkKind.parseIDs(*req.DiseaseIDs)
		if msg != "" {
			return patch, msg
		}
		patch.diseaseIDs = ids
	}
	if req.AllergyIDs != nil {
		ids, msg := allergyLinkKind.parseIDs(*req.AllergyIDs)
		if msg != "" {
			return patch, msg
		}
		patch.allergyIDs = ids
	}
	if msg := validateNewDisease(req.NewDisease); msg != "" {
		return patch, msg
	}
	if req.Reminders != nil {
		reminders, msg := parseVisitReminders(*req.Reminders, true)
		if msg != "" {
			return patch, msg
		}
		patch.reminders = reminders
	}
	followUp, msg := parseFollowUp(req.FollowUp)
	if msg != "" {
		return patch, msg
	}
	patch.followUp = followUp
	return patch, ""
}

// updateAllergyLinks применяет allergy_ids.
func (w *vetVisitWriter) updateAllergyLinks(visit models.VetVisitDB, patch vetVisitPatch) error {
	if patch.req.AllergyIDs == nil {
		return nil
	}
	if err := allergyLinkKind.ensureOfPet(w.tx, visit.PetID, patch.allergyIDs); err != nil {
		return err
	}
	return database.VetVisitAllergyLinks.ReplaceVisibleWith(w.tx, visit.ID, patch.allergyIDs)
}

// updateLinks применяет disease_ids, allergy_ids и new_disease. date — итоговая
// дата визита.
func (w *vetVisitWriter) updateLinks(visit models.VetVisitDB, patch vetVisitPatch, date time.Time) error {
	if err := w.updateAllergyLinks(visit, patch); err != nil {
		return err
	}
	if patch.req.DiseaseIDs == nil && patch.req.NewDisease == nil {
		return nil
	}
	desired := patch.diseaseIDs
	if patch.req.DiseaseIDs == nil {
		links, err := database.VetVisitDiseaseLinks.VisibleWith(w.tx, []uuid.UUID{visit.ID})
		if err != nil {
			return err
		}
		desired = links[visit.ID]
	} else if err := diseaseLinkKind.ensureOfPet(w.tx, visit.PetID, desired); err != nil {
		return err
	}

	if patch.req.NewDisease != nil {
		// Повторная отправка запроса: болезнь, уже созданная вместе с этим
		// визитом, используется снова. Поиск идёт до замены связей.
		name := patch.req.NewDisease.Name
		diseaseID, found, err := database.FindLinkedDiseaseWith(w.tx, visit.ID, name, date)
		if err != nil {
			return err
		}
		if !found {
			diseaseID, err = w.createNewDisease(visit.PetID, name, date)
			if err != nil {
				return err
			}
		}
		if !containsUUID(desired, diseaseID) {
			desired = append(desired, diseaseID)
		}
	}
	if len(desired) > models.VetPassportMaxDiseaseLinks {
		return visitBadRequest(tooManyDiseasesMessage)
	}
	return database.VetVisitDiseaseLinks.ReplaceVisibleWith(w.tx, visit.ID, desired)
}

func containsUUID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// update применяет проверенный запрос редактирования к заблокированному визиту.
func (w *vetVisitWriter) update(current models.VetVisitDB, patch vetVisitPatch) error {
	req := patch.req
	next := current
	if patch.date != nil {
		next.VisitDate = *patch.date
	}
	if patch.timeOfDay != nil {
		next.VisitTime = *patch.timeOfDay
	}
	oldMoment, newMoment := visitMomentOf(current), visitMomentOf(next)
	momentChanged := !oldMoment.equal(newMoment)

	var upd database.VetVisitUpdate
	if momentChanged {
		upd.VisitDate = &newMoment.date
		upd.VisitTime = &newMoment.timeOfDay
	}
	if req.Reason != nil {
		next.Reason = *req.Reason
		upd.Reason = req.Reason
	}
	if req.Clinic != nil {
		next.Clinic = sql.NullString{String: *req.Clinic, Valid: *req.Clinic != ""}
		upd.Clinic = &next.Clinic
	}
	if req.Cost.Set {
		next.Cost = sql.NullFloat64{}
		if req.Cost.Value != nil {
			next.Cost = sql.NullFloat64{Float64: roundCost(*req.Cost.Value), Valid: true}
		}
		upd.Cost = &next.Cost
	}
	if req.Note != nil {
		note := sql.NullString{String: *req.Note, Valid: *req.Note != ""}
		upd.Note = &note
	}
	if err := w.updateLinks(current, patch, newMoment.date); err != nil {
		return err
	}
	if err := database.UpdateVetVisitWith(w.tx, current.ID, upd); err != nil {
		return err
	}

	completed := current.CompletedAt.Valid
	valueChanged := next.Reason != current.Reason || next.Clinic != current.Clinic
	switch {
	case momentChanged && newMoment.reached(w.loc, w.now):
		if completed {
			if err := w.syncFact(next, true); err != nil {
				return err
			}
		} else {
			if _, err := w.complete(next); err != nil {
				return err
			}
			completed = true
		}
	case momentChanged && completed:
		if err := w.uncomplete(next); err != nil {
			return err
		}
		completed = false
	case completed && valueChanged:
		if err := w.syncFact(next, false); err != nil {
			return err
		}
	}

	if completed {
		if len(patch.reminders) > 0 {
			return visitBadRequest("Напоминания задаются только у запланированного визита")
		}
	} else {
		plans, err := database.ListVetVisitPlansWith(w.tx, []uuid.UUID{current.ID}, true)
		if err != nil {
			return err
		}
		if req.Reminders != nil {
			err = w.replaceReminders(current.PetID, current.ID, next.Reason, newMoment, plans, patch.reminders, momentChanged)
		} else if momentChanged {
			err = w.shiftReminders(oldMoment, newMoment, plans)
		}
		if err != nil {
			return err
		}
		if momentChanged || next.Reason != current.Reason {
			if err := w.refreshReminderValues(current.ID, next.Reason, newMoment); err != nil {
				return err
			}
		}
	}

	return w.followUp(next, patch.followUp)
}

// UpdateVetVisitHandler обрабатывает PATCH /vet-visits/{id}.
func UpdateVetVisitHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !resolveWritableVetVisit(w, id, userID) {
		return
	}
	var req models.UpdateVetVisitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	patch, msg := parseVetVisitPatch(req)
	if msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		writer := &vetVisitWriter{tx: tx, userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}
		current, err := database.GetVetVisitByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if err := writer.update(*current, patch); err != nil {
			return err
		}
		orphanKeys = writer.orphanKeys
		return nil
	})
	if err != nil {
		writeVetPassportTxError(w, err, vetVisitNotFoundMessage, "Ошибка обновления визита")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	w.WriteHeader(http.StatusNoContent)
}

// CompleteVetVisitHandler обрабатывает POST /vet-visits/{id}/complete: отмечает
// состоявшимся запланированный визит, момент которого наступил.
func CompleteVetVisitHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !resolveWritableVetVisit(w, id, userID) {
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	var eventID uuid.UUID
	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		writer := &vetVisitWriter{tx: tx, userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}
		visit, err := database.GetVetVisitByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if visit.CompletedAt.Valid {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Визит уже состоялся")
		}
		if !visitMomentOf(*visit).reached(loc, writer.now) {
			return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, "Момент визита ещё не наступил")
		}
		eventID, err = writer.complete(*visit)
		orphanKeys = writer.orphanKeys
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, vetVisitNotFoundMessage, "Не удалось отметить визит")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	writeJSON(w, http.StatusOK, models.CompleteVetVisitResponse{EventID: eventID.String()})
}

// DeleteVetVisitHandler обрабатывает DELETE /vet-visits/{id}: мягко удаляет
// визит и его факт, напоминания — жёстко. Повторный визит остаётся.
func DeleteVetVisitHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !resolveWritableVetVisit(w, id, userID) {
		return
	}

	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		writer := &vetVisitWriter{tx: tx, userID: userID, now: time.Now().UTC()}
		visit, err := database.GetVetVisitByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if err := database.SoftDeleteVetVisitWith(tx, id); err != nil {
			return err
		}
		if err := writer.deleteFact(visit.EventID); err != nil {
			return err
		}
		plans, err := database.ListVetVisitPlansWith(tx, []uuid.UUID{id}, true)
		if err != nil {
			return err
		}
		if err := writer.deletePlans(plans); err != nil {
			return err
		}
		orphanKeys = writer.orphanKeys
		return nil
	})
	if err != nil {
		writeVetPassportTxError(w, err, vetVisitNotFoundMessage, "Ошибка удаления визита")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	w.WriteHeader(http.StatusNoContent)
}
