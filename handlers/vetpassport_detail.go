package handlers

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/google/uuid"

	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
)

// Детальное чтение записей Ветпаспорта: GET /{entity}/{id}. Ответ — та же
// форма, что элемент списка, плюс `files` (см. «Общие требования: Файлы
// сущностей», раздел про чтение). Доступ — любая роль у питомца записи.

// loadVetPassportFiles читает подтверждённые файлы записи и подписывает
// ссылки; при ошибке сама отвечает 500.
func loadVetPassportFiles(w http.ResponseWriter, r *http.Request, ownerType string, id uuid.UUID) ([]models.EventFileItem, bool) {
	files, err := database.GetFilesForOwner(ownerType, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения файлов")
		return nil, false
	}
	items, err := presignFileItems(r, files)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на файл")
		return nil, false
	}
	return items, true
}

// resolveVetPassportDetail выполняет общую часть детального чтения: ошибки
// выборки записи, проверка доступа на чтение, файлы и автор.
func resolveVetPassportDetail(w http.ResponseWriter, r *http.Request, table database.VetPassportTable, ownerType string, id uuid.UUID, petIDOf func() (uuid.UUID, error), notFoundMessage string) (files []models.EventFileItem, author *models.EventAuthor, ok bool) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return nil, nil, false
	}
	petID, err := petIDOf()
	if err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, notFoundMessage)
			return nil, nil, false
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения записи")
		return nil, nil, false
	}
	if !resolvePetChildAccess(w, petID, userID, petNeedRead, notFoundMessage) {
		return nil, nil, false
	}
	files, ok = loadVetPassportFiles(w, r, ownerType, id)
	if !ok {
		return nil, nil, false
	}
	authors, err := vetPassportAuthors(userID, table, petID, []uuid.UUID{id})
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения автора записи")
		return nil, nil, false
	}
	return files, authors[id], true
}

func GetVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var item *models.VaccinationDB
	files, author, ok := resolveVetPassportDetail(w, r, database.VaccinationTable, vaccinationFileOwnerType, id, func() (uuid.UUID, error) {
		var err error
		item, err = database.GetVaccinationByIDForUpdate(id)
		if err != nil {
			return uuid.Nil, err
		}
		return item.PetID, nil
	}, "Прививка не найдена")
	if !ok {
		return
	}
	extraPlans, err := database.ListVaccinationExtraPlansWith(database.DB, []uuid.UUID{id}, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения дополнительных напоминаний прививки")
		return
	}
	resp := models.VaccinationDetailResponse{
		VaccinationResponse: vaccinationResponseFromDB(*item, groupVaccinationExtraReminders(extraPlans)[id], len(files)),
		Files:               files,
	}
	resp.Author = author
	writeJSON(w, http.StatusOK, resp)
}

func GetDiseaseHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var item *models.DiseaseDB
	files, author, ok := resolveVetPassportDetail(w, r, database.DiseaseTable, diseaseFileOwnerType, id, func() (uuid.UUID, error) {
		var err error
		item, err = database.GetDiseaseByIDForUpdate(id)
		if err != nil {
			return uuid.Nil, err
		}
		return item.PetID, nil
	}, diseaseNotFoundMessage)
	if !ok {
		return
	}
	history, err := database.GetDiseaseHistoryWith(database.DB, []uuid.UUID{id})
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения истории заболевания")
		return
	}
	resp := models.DiseaseDetailResponse{DiseaseResponse: diseaseResponseFromDB(*item, history[id], len(files)), Files: files}
	resp.Author = author
	writeJSON(w, http.StatusOK, resp)
}

func GetVetVisitHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var item *models.VetVisitDB
	files, author, ok := resolveVetPassportDetail(w, r, database.VetVisitTable, vetVisitFileOwnerType, id, func() (uuid.UUID, error) {
		var err error
		item, err = database.GetVetVisitByIDForUpdate(id)
		if err != nil {
			return uuid.Nil, err
		}
		return item.PetID, nil
	}, vetVisitNotFoundMessage)
	if !ok {
		return
	}
	links, err := database.VetVisitDiseaseLinks.VisibleWith(database.DB, []uuid.UUID{id})
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения связей визита")
		return
	}
	allergies, err := database.VetVisitAllergyLinks.VisibleWith(database.DB, []uuid.UUID{id})
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения связей визита")
		return
	}
	plans, err := database.ListVetVisitPlansWith(database.DB, []uuid.UUID{id}, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения напоминаний визита")
		return
	}
	resp := models.VetVisitDetailResponse{
		VetVisitResponse: vetVisitResponseFromDB(*item, visitLinks{diseases: links[id], allergies: allergies[id]}, groupVetVisitReminders(plans)[id], len(files)),
		Files:            files,
	}
	resp.Author = author
	writeJSON(w, http.StatusOK, resp)
}

func GetAllergyHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var item *models.AllergyDB
	files, author, ok := resolveVetPassportDetail(w, r, database.AllergyTable, allergyFileOwnerType, id, func() (uuid.UUID, error) {
		var err error
		item, err = database.GetAllergyByIDForUpdate(id)
		if err != nil {
			return uuid.Nil, err
		}
		return item.PetID, nil
	}, "Аллергия не найдена")
	if !ok {
		return
	}
	resp := models.AllergyDetailResponse{AllergyResponse: allergyResponseFromDB(*item, len(files)), Files: files}
	resp.Author = author
	writeJSON(w, http.StatusOK, resp)
}

func GetMedicationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	item, err := database.GetMedicationByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, medicationNotFoundMessage, "Ошибка получения курса лекарств")
		return
	}
	if !resolvePetChildAccess(w, item.PetID, userID, petNeedRead, medicationNotFoundMessage) {
		return
	}
	files, ok := loadVetPassportFiles(w, r, medicationFileOwnerType, id)
	if !ok {
		return
	}
	responses, err := medicationResponses(userID, item.PetID, []models.MedicationDB{*item}, loc, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения курса лекарств")
		return
	}
	resp := models.MedicationDetailResponse{MedicationResponse: responses[0], Files: files}
	resp.FilesCount = len(files)
	writeJSON(w, http.StatusOK, resp)
}
