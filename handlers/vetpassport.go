// Package handlers: общее для сущностей Ветпаспорта (медкарты питомца) —
// вакцинаций, болезней, визитов, аллергий и лекарств — и аллергии. Остальные
// сущности живут в своих файлах (vaccination.go, disease.go, vet_visit.go,
// medication.go). Доступ по роли пользователя у питомца: чтение — любая роль,
// запись — owner или full; soft-delete; до 10 файлов через generic-механизм
// (files.go). PATCH/DELETE болезней, визитов, аллергий и лекарств отвечают 204,
// POST создания — только {id}.
package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// owner_type для generic-механизма файлов сущностей (см. handlers/files.go).
// ---------------------------------------------------------------------------

const (
	vaccinationFileOwnerType = "vaccination_file"
	diseaseFileOwnerType     = "disease_file"
	vetVisitFileOwnerType    = "vet_visit_file"
	allergyFileOwnerType     = "allergy_file"
	medicationFileOwnerType  = "medication_file"

	// vetPassportFileMaxCount — лимит кардинальности «до N» для всех 5
	// owner_type ветпаспорта, тот же, что и у event_file.
	vetPassportFileMaxCount = 10
)

var vetPassportFileContentTypes = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
	"application/pdf": true,
}

// ---------------------------------------------------------------------------
// Диспетчер /pet/{id}/<child> (см. PetByIDHandler в handlers/pet.go).
// ---------------------------------------------------------------------------

type petChildResourceHandler struct {
	list   func(w http.ResponseWriter, r *http.Request, petID uuid.UUID)
	create func(w http.ResponseWriter, r *http.Request, petID uuid.UUID)
}

var petChildResourceHandlers = map[string]petChildResourceHandler{
	"vaccinations": {list: GetPetVaccinationsHandler, create: CreateVaccinationHandler},
	"diseases":     {list: GetPetDiseasesHandler, create: CreateDiseaseHandler},
	"vet-visits":   {list: GetPetVetVisitsHandler, create: CreateVetVisitHandler},
	"allergies":    {list: GetPetAllergiesHandler, create: CreateAllergyHandler},
	"medications":  {list: GetPetMedicationsHandler, create: CreateMedicationHandler},
}

// ---------------------------------------------------------------------------
// Общие хелперы.
// ---------------------------------------------------------------------------

// parseIDFromPath разбирает первый сегмент пути после prefix как UUID —
// обобщение parseEventIDFromPath/parsePetIDFromPath (handlers/ownership.go)
// для новых сущностей ветпаспорта.
func parseIDFromPath(r *http.Request, prefix string) (uuid.UUID, error) {
	segments := pathSegments(r, prefix)
	if len(segments) == 0 {
		return uuid.Nil, fmt.Errorf("пустой id")
	}
	return uuid.Parse(segments[0])
}

func parseDateOnly(s string) (time.Time, error) {
	return time.Parse("2006-01-02", s)
}

func isValidDateOnly(s string) bool {
	_, err := parseDateOnly(s)
	return err == nil
}

var timeOfDayRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)(:([0-5]\d))?$`)

// isValidTimeOfDay проверяет формат "HH:MM" или "HH:MM:SS" (OpenAPI
// format=time), используемый administered_time/next_time в
// GetVaccinationRequest.
func isValidTimeOfDay(s string) bool {
	return timeOfDayRe.MatchString(s)
}

// eventDateString — момент времени в формате поля date запроса создания
// события (RFC3339, UTC).
func eventDateString(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// writeVetPassportTxError превращает ошибку транзакции в ответ: ошибки с
// HTTP-статусом — как есть, sql.ErrNoRows — 404, остальное — 500.
func writeVetPassportTxError(w http.ResponseWriter, err error, notFoundMessage, internalMessage string) {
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
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, notFoundMessage)
		return
	}
	log.Printf("%s: %v", internalMessage, err)
	writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, internalMessage)
}

// resolvePetForVetPassportCreate проверяет, что питомец petID существует,
// доступен userID с ролью owner или full и не удалён — то же правило, что и у
// CreateEventHandler (handlers/events.go): питомца без доступа нет — 404, роль
// view — 403, а создание дочерней сущности медкарты для удалённого питомца
// запрещено отдельной ошибкой 400, а не общим 404 (мягко удалённый чужой
// питомец участнику не виден — 404).
func resolvePetForVetPassportCreate(w http.ResponseWriter, petID uuid.UUID, userID string) (ok bool) {
	accessible, err := database.GetAccessiblePetsWith(database.DB, userID, []uuid.UUID{petID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения питомца")
		return false
	}
	pet, found := accessible[petID]
	if !found {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, fmt.Sprintf("Питомец %s не найден", petID))
		return false
	}
	if !database.CanWriteRole(pet.Role) {
		writeForbidden(w)
		return false
	}
	if pet.Deleted {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Невозможно создать запись, так как питомец удален")
		return false
	}
	return true
}

// replayVetPassportCreate реализует дедупликацию POST создания сущности
// ветпаспорта по заголовку Idempotency-Key — тот же механизм, что у
// POST /events: ключ хранится в строке сущности, уникален на пару
// (pet_id, idempotency_key). Если запись с таким ключом уже есть, отвечает
// тем же `201 {id}`, что и первый успешный запрос, и возвращает true —
// вызывающий хендлер на этом завершается. Вызывается дважды: перед вставкой
// (обычный повтор после обрыва соединения) и после нарушения уникального
// индекса при вставке (гонка параллельных запросов с одним ключом).
// Возвращает false, если ключ не передан или запись не найдена (тогда
// создание продолжается как обычно); ошибка поиска — 500 и true.
func replayVetPassportCreate(w http.ResponseWriter, table database.VetPassportTable, petID uuid.UUID, idempotencyKey string) (handled bool) {
	if idempotencyKey == "" {
		return false
	}
	existingID, err := database.GetVetPassportEntityIDByIdempotencyKey(table, petID, idempotencyKey)
	if err == sql.ErrNoRows {
		return false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
		return true
	}
	writeJSON(w, http.StatusCreated, models.IDResponse{ID: existingID.String()})
	return true
}

// ---------------------------------------------------------------------------
// Allergy
// ---------------------------------------------------------------------------

func allergyResponseFromDB(a models.AllergyDB, filesCount int) models.AllergyResponse {
	resp := models.AllergyResponse{
		ID:         a.ID.String(),
		PetID:      a.PetID.String(),
		Allergen:   a.Allergen,
		Severity:   a.Severity,
		FilesCount: filesCount,
	}
	if a.Reaction.Valid {
		resp.Reaction = &a.Reaction.String
	}
	if a.DetectedDate.Valid {
		s := a.DetectedDate.Time.Format("2006-01-02")
		resp.DetectedDate = &s
	}
	if a.Note.Valid {
		resp.Note = &a.Note.String
	}
	return resp
}

func validateCreateAllergyRequest(req models.CreateAllergyRequest) string {
	if strings.TrimSpace(req.Allergen) == "" || len(req.Allergen) > models.AllergyAllergenMaxLen {
		return "Некорректное значение allergen"
	}
	if req.Reaction != nil && len(*req.Reaction) > models.AllergyReactionMaxLen {
		return "Поле reaction превышает допустимую длину"
	}
	if req.DetectedDate != nil && *req.DetectedDate != "" && !isValidDateOnly(*req.DetectedDate) {
		return "Некорректный формат detected_date, ожидается YYYY-MM-DD"
	}
	if !models.IsValidAllergySeverity(req.Severity) {
		return "Некорректное значение severity"
	}
	if req.Note != nil && len(*req.Note) > models.AllergyNoteMaxLen {
		return "Поле note превышает допустимую длину"
	}
	return ""
}

func GetPetAllergiesHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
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
	items, err := database.GetAllergiesByPetID(petID, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения аллергий")
		return
	}
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	filesCounts, err := database.CountFilesForOwners(allergyFileOwnerType, ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения количества файлов")
		return
	}
	authors, err := vetPassportAuthors(userID, database.AllergyTable, petID, ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения авторов аллергий")
		return
	}
	resp := models.AllergyListResponse{Items: make([]models.AllergyResponse, 0, len(items))}
	for _, it := range items {
		item := allergyResponseFromDB(it, filesCounts[it.ID])
		item.Author = authors[it.ID]
		resp.Items = append(resp.Items, item)
	}
	writeJSON(w, http.StatusOK, resp)
}

func CreateAllergyHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req models.CreateAllergyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}
	if msg := validateCreateAllergyRequest(req); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	if !resolvePetForVetPassportCreate(w, petID, userID) {
		return
	}
	if replayVetPassportCreate(w, database.AllergyTable, petID, idempotencyKey) {
		return
	}
	newID, err := database.InsertAllergy(petID, userID, req, idempotencyKey)
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) && replayVetPassportCreate(w, database.AllergyTable, petID, idempotencyKey) {
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось создать аллергию")
		return
	}
	writeJSON(w, http.StatusCreated, models.IDResponse{ID: newID.String()})
}

func AllergyByIDHandler(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDFromPath(r, "/allergies/")
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id аллергии")
		return
	}
	switch r.Method {
	case http.MethodGet:
		GetAllergyHandler(w, r, id)
	case http.MethodPatch:
		UpdateAllergyHandler(w, r, id)
	case http.MethodDelete:
		DeleteAllergyHandler(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

func UpdateAllergyHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	allergy, err := database.GetAllergyByIDForUpdate(id)
	if err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Аллергия не найдена")
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения аллергии")
		return
	}
	if !resolvePetChildAccess(w, allergy.PetID, userID, petNeedWrite, "Аллергия не найдена") {
		return
	}
	var req models.UpdateAllergyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if req.Allergen != nil && (strings.TrimSpace(*req.Allergen) == "" || len(*req.Allergen) > models.AllergyAllergenMaxLen) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение allergen")
		return
	}
	if req.Reaction != nil && len(*req.Reaction) > models.AllergyReactionMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле reaction превышает допустимую длину")
		return
	}
	if req.DetectedDate != nil && *req.DetectedDate != "" && !isValidDateOnly(*req.DetectedDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат detected_date, ожидается YYYY-MM-DD")
		return
	}
	if req.Severity != nil && !models.IsValidAllergySeverity(*req.Severity) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение severity")
		return
	}
	if req.Note != nil && len(*req.Note) > models.AllergyNoteMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле note превышает допустимую длину")
		return
	}
	if err := database.UpdateAllergy(id, req); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка обновления аллергии")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func DeleteAllergyHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	allergy, err := database.GetAllergyByIDForUpdate(id)
	if err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Аллергия не найдена")
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения аллергии")
		return
	}
	if !resolvePetChildAccess(w, allergy.PetID, userID, petNeedWrite, "Аллергия не найдена") {
		return
	}
	if err := database.SoftDeleteAllergy(id); err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Аллергия не найдена")
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка удаления аллергии")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
