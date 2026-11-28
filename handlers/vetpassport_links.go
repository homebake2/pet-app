// Связи записей Ветпаспорта: болезни визита и лекарства, визит назначения
// лекарства. Связываются только неудалённые записи одного питомца.
package handlers

import (
	"database/sql"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const tooManyDiseasesMessage = "Не более 10 болезней у одной записи"

// exceedsLen сообщает, что необязательный текст длиннее max символов.
func exceedsLen(s *string, max int) bool {
	return s != nil && utf8.RuneCountInString(*s) > max
}

// isRequiredText: непустой (не только пробелы) текст не длиннее max символов.
func isRequiredText(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max
}

func uuidStrings(ids []uuid.UUID) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		result = append(result, id.String())
	}
	return result
}

// parseDiseaseIDs разбирает disease_ids: не более 10 различных UUID. Непустое
// msg — текст ответа 400.
func parseDiseaseIDs(raw []string) (ids []uuid.UUID, msg string) {
	if len(raw) > models.VetPassportMaxDiseaseLinks {
		return nil, tooManyDiseasesMessage
	}
	ids = make([]uuid.UUID, 0, len(raw))
	seen := make(map[uuid.UUID]bool, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, "Некорректный ID болезни"
		}
		if seen[id] {
			return nil, "Поле disease_ids не должно содержать повторяющихся значений"
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, ""
}

// ensurePetDiseases проверяет, что все ids — неудалённые болезни питомца.
func ensurePetDiseases(exec database.Executor, petID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	count, err := database.CountPetDiseasesWith(exec, petID, ids)
	if err != nil {
		return err
	}
	if count != len(ids) {
		return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Связанная болезнь не найдена у питомца")
	}
	return nil
}

// ensurePetVetVisit проверяет, что заданный визит — неудалённый визит питомца.
func ensurePetVetVisit(exec database.Executor, petID uuid.UUID, visitID uuid.NullUUID) error {
	if !visitID.Valid {
		return nil
	}
	exists, err := database.IsPetVetVisitWith(exec, petID, visitID.UUID)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if !exists {
		return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Связанный визит не найден у питомца")
	}
	return nil
}
