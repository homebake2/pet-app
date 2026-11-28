// Заболевания: список, создание, редактирование с историей состояний,
// удаление.
package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const diseaseNotFoundMessage = "Заболевание не найдено"

func diseaseResponseFromDB(d models.DiseaseDB, history []models.DiseaseStateChange, filesCount int) models.DiseaseResponse {
	if history == nil {
		history = []models.DiseaseStateChange{}
	}
	resp := models.DiseaseResponse{
		ID:            d.ID.String(),
		PetID:         d.PetID.String(),
		Name:          d.Name,
		DiagnosedDate: d.DiagnosedDate.Format("2006-01-02"),
		Status:        d.Status,
		IsChronic:     d.IsChronic,
		ResolvedDate:  nullTimeToDateStrPtr(d.ResolvedDate),
		History:       history,
		FilesCount:    filesCount,
	}
	if d.Note.Valid {
		resp.Note = &d.Note.String
	}
	return resp
}

// validateDiseaseState проверяет согласованность состояния: remission — только
// у хронической болезни, дата выздоровления — только у вылеченной и не раньше
// даты диагноза.
func validateDiseaseState(status string, isChronic bool, resolved sql.NullTime, diagnosed time.Time) string {
	if status == models.DiseaseStatusRemission && !isChronic {
		return "Состояние remission допустимо только у хронической болезни (is_chronic=true)"
	}
	if !resolved.Valid {
		return ""
	}
	if status != models.DiseaseStatusCured {
		return "Поле resolved_date допустимо только при status=cured"
	}
	if resolved.Time.Before(dateOnlyUTC(diagnosed)) {
		return "Дата выздоровления не может быть раньше даты диагноза"
	}
	return ""
}

// validateCreateDiseaseRequest — общая проверка создания и переноса локальных
// данных.
func validateCreateDiseaseRequest(req models.CreateDiseaseRequest) string {
	if !isRequiredText(req.Name, models.DiseaseNameMaxLen) {
		return "Некорректное значение name"
	}
	diagnosed, err := parseDateOnly(req.DiagnosedDate)
	if err != nil {
		return "Некорректный формат diagnosed_date, ожидается YYYY-MM-DD"
	}
	if !models.IsValidDiseaseStatus(req.Status) {
		return "Некорректное значение status"
	}
	var resolved sql.NullTime
	if req.ResolvedDate != nil && *req.ResolvedDate != "" {
		date, err := parseDateOnly(*req.ResolvedDate)
		if err != nil {
			return "Некорректный формат resolved_date, ожидается YYYY-MM-DD"
		}
		resolved = sql.NullTime{Time: date, Valid: true}
	}
	if req.StatusDate != nil && *req.StatusDate != "" && !isValidDateOnly(*req.StatusDate) {
		return "Некорректный формат status_date, ожидается YYYY-MM-DD"
	}
	if exceedsLen(req.Note, models.DiseaseNoteMaxLen) {
		return "Поле note превышает допустимую длину"
	}
	return validateDiseaseState(req.Status, req.IsChronic != nil && *req.IsChronic, resolved, diagnosed)
}

// diseaseResponses строит ответы болезней одного питомца.
func diseaseResponses(userID string, petID uuid.UUID, items []models.DiseaseDB) ([]models.DiseaseResponse, error) {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	filesCounts, err := database.CountFilesForOwners(diseaseFileOwnerType, ids)
	if err != nil {
		return nil, err
	}
	authors, err := vetPassportAuthors(userID, database.DiseaseTable, petID, ids)
	if err != nil {
		return nil, err
	}
	history, err := database.GetDiseaseHistoryWith(database.DB, ids)
	if err != nil {
		return nil, err
	}
	responses := make([]models.DiseaseResponse, 0, len(items))
	for _, it := range items {
		item := diseaseResponseFromDB(it, history[it.ID], filesCounts[it.ID])
		item.Author = authors[it.ID]
		responses = append(responses, item)
	}
	return responses, nil
}

func GetPetDiseasesHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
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
	items, err := database.GetDiseasesByPetID(petID, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения заболеваний")
		return
	}
	responses, err := diseaseResponses(userID, petID, items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения заболеваний")
		return
	}
	writeJSON(w, http.StatusOK, models.DiseaseListResponse{Items: responses})
}

// insertDiseaseWithHistory вставляет заболевание и первую запись истории с
// датой historyDate.
func insertDiseaseWithHistory(exec database.Executor, insert database.DiseaseInsert, historyDate time.Time) (uuid.UUID, error) {
	id, err := database.InsertDiseaseWith(exec, insert)
	if err != nil {
		return uuid.Nil, err
	}
	return id, database.AddDiseaseStateWith(exec, id, insert.Status, historyDate)
}

func CreateDiseaseHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req models.CreateDiseaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}
	if msg := validateCreateDiseaseRequest(req); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	if !resolvePetForVetPassportCreate(w, petID, userID) {
		return
	}
	if replayVetPassportCreate(w, database.DiseaseTable, petID, idempotencyKey) {
		return
	}

	var newID uuid.UUID
	err := database.RunInTx(func(tx *sql.Tx) error {
		insert, err := database.DiseaseInsertFromRequest(petID, userID, req)
		if err != nil {
			return err
		}
		insert.IdempotencyKey = idempotencyKey
		historyDate := insert.DiagnosedDate
		if req.StatusDate != nil && *req.StatusDate != "" {
			historyDate, err = parseDateOnly(*req.StatusDate)
			if err != nil {
				return err
			}
		}
		newID, err = insertDiseaseWithHistory(tx, insert, historyDate)
		return err
	})
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) && replayVetPassportCreate(w, database.DiseaseTable, petID, idempotencyKey) {
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось создать заболевание")
		return
	}
	writeJSON(w, http.StatusCreated, models.IDResponse{ID: newID.String()})
}

func DiseaseByIDHandler(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDFromPath(r, "/diseases/")
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id заболевания")
		return
	}
	switch r.Method {
	case http.MethodGet:
		GetDiseaseHandler(w, r, id)
	case http.MethodPatch:
		UpdateDiseaseHandler(w, r, id)
	case http.MethodDelete:
		DeleteDiseaseHandler(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// resolveWritableDisease находит заболевание и проверяет право записи.
func resolveWritableDisease(w http.ResponseWriter, id uuid.UUID, userID string) (*models.DiseaseDB, bool) {
	disease, err := database.GetDiseaseByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, diseaseNotFoundMessage, "Ошибка получения заболевания")
		return nil, false
	}
	if !resolvePetChildAccess(w, disease.PetID, userID, petNeedWrite, diseaseNotFoundMessage) {
		return nil, false
	}
	return disease, true
}

// validateUpdateDiseaseShape проверяет формат переданных полей.
func validateUpdateDiseaseShape(req models.UpdateDiseaseRequest) string {
	if req.Name != nil && !isRequiredText(*req.Name, models.DiseaseNameMaxLen) {
		return "Некорректное значение name"
	}
	if req.DiagnosedDate != nil && !isValidDateOnly(*req.DiagnosedDate) {
		return "Некорректный формат diagnosed_date, ожидается YYYY-MM-DD"
	}
	if req.Status != nil && !models.IsValidDiseaseStatus(*req.Status) {
		return "Некорректное значение status"
	}
	if req.ResolvedDate != nil && *req.ResolvedDate != "" && !isValidDateOnly(*req.ResolvedDate) {
		return "Некорректный формат resolved_date, ожидается YYYY-MM-DD"
	}
	if req.StatusDate != nil && *req.StatusDate != "" && !isValidDateOnly(*req.StatusDate) {
		return "Некорректный формат status_date, ожидается YYYY-MM-DD"
	}
	if exceedsLen(req.Note, models.DiseaseNoteMaxLen) {
		return "Поле note превышает допустимую длину"
	}
	return ""
}

// diseaseUpdateFrom накладывает запрос на текущее состояние болезни.
// stateDate задана, только если состояние действительно меняется: тогда к
// истории добавляется запись.
func diseaseUpdateFrom(current models.DiseaseDB, req models.UpdateDiseaseRequest) (update database.DiseaseUpdate, stateDate *time.Time, msg string) {
	status := current.Status
	if req.Status != nil {
		status = *req.Status
	}
	isChronic := current.IsChronic
	if req.IsChronic != nil {
		isChronic = *req.IsChronic
	}
	diagnosed := current.DiagnosedDate
	if req.DiagnosedDate != nil {
		date, err := parseDateOnly(*req.DiagnosedDate)
		if err != nil {
			return update, nil, "Некорректный формат diagnosed_date, ожидается YYYY-MM-DD"
		}
		diagnosed = date
		update.DiagnosedDate = &date
	}

	// Перевод из cured в другое состояние очищает дату выздоровления.
	var resolved sql.NullTime
	if status == models.DiseaseStatusCured {
		resolved = current.ResolvedDate
	}
	if req.ResolvedDate != nil {
		resolved = sql.NullTime{}
		if *req.ResolvedDate != "" {
			date, err := parseDateOnly(*req.ResolvedDate)
			if err != nil {
				return update, nil, "Некорректный формат resolved_date, ожидается YYYY-MM-DD"
			}
			resolved = sql.NullTime{Time: date, Valid: true}
		}
	}

	if status != current.Status {
		if req.StatusDate == nil || *req.StatusDate == "" {
			return update, nil, "При изменении status поле status_date обязательно"
		}
		date, err := parseDateOnly(*req.StatusDate)
		if err != nil {
			return update, nil, "Некорректный формат status_date, ожидается YYYY-MM-DD"
		}
		stateDate = &date
		update.Status = &status
	}
	if msg := validateDiseaseState(status, isChronic, resolved, diagnosed); msg != "" {
		return update, nil, msg
	}

	update.Name = req.Name
	update.IsChronic = req.IsChronic
	update.ResolvedDate = &resolved
	if req.Note != nil {
		note := sql.NullString{String: *req.Note, Valid: *req.Note != ""}
		update.Note = &note
	}
	return update, stateDate, ""
}

func UpdateDiseaseHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableDisease(w, id, userID); !ok {
		return
	}
	var req models.UpdateDiseaseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if msg := validateUpdateDiseaseShape(req); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	err := database.RunInTx(func(tx *sql.Tx) error {
		current, err := database.GetDiseaseByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		update, stateDate, msg := diseaseUpdateFrom(*current, req)
		if msg != "" {
			return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		}
		if err := database.UpdateDiseaseWith(tx, id, update); err != nil {
			return err
		}
		if stateDate == nil {
			return nil
		}
		return database.AddDiseaseStateWith(tx, id, *update.Status, *stateDate)
	})
	if err != nil {
		writeVetPassportTxError(w, err, diseaseNotFoundMessage, "Ошибка обновления заболевания")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func DeleteDiseaseHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolveWritableDisease(w, id, userID); !ok {
		return
	}
	if err := database.SoftDeleteDisease(id); err != nil {
		writeVetPassportTxError(w, err, diseaseNotFoundMessage, "Ошибка удаления заболевания")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
