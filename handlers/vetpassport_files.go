package handlers

import (
	"fmt"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"

	"github.com/google/uuid"
)

// GetVetpassportFilesHandler обрабатывает GET /pet/{id}/vetpassport/files — все
// файлы записей Ветпаспорта питомца (представление «Документы»). Доступ — любая
// роль у питомца.
func GetVetpassportFilesHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}
	rows, err := database.ListVetpassportFiles(petID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения файлов")
		return
	}
	items, err := vetpassportFileItems(r, rows)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на файл")
		return
	}
	writeJSON(w, http.StatusOK, models.VetpassportFilesResponse{Items: items})
}

func vetpassportFileItems(r *http.Request, rows []database.VetpassportFileRow) ([]models.VetpassportFileItem, error) {
	items := make([]models.VetpassportFileItem, 0, len(rows))
	if len(rows) == 0 {
		return items, nil
	}
	if storage == nil {
		return nil, fmt.Errorf("хранилище файлов не сконфигурировано")
	}
	for _, row := range rows {
		url, err := storage.PresignGetURL(r.Context(), row.ObjectKey)
		if err != nil {
			return nil, err
		}
		item := models.VetpassportFileItem{
			FileID:      row.FileID.String(),
			URL:         url,
			ContentType: row.ContentType,
			RecordType:  row.RecordType,
			RecordID:    row.RecordID.String(),
			RecordTitle: row.RecordTitle,
			RecordDate:  nullTimeToDateStrPtr(row.RecordDate),
		}
		if row.Filename.Valid {
			item.Filename = &row.Filename.String
		}
		items = append(items, item)
	}
	return items, nil
}
