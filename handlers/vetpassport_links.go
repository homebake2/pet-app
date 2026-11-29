// Связи записей Ветпаспорта: болезни и аллергии визита и лекарства, визит
// назначения лекарства. Связываются только неудалённые записи одного питомца.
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

const (
	tooManyDiseasesMessage  = "Не более 10 болезней у одной записи"
	tooManyAllergiesMessage = "Не более 10 аллергий у одной записи"
)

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

// linkKind — поле запроса со связями и тексты его ошибок.
type linkKind struct {
	links          database.RecordLinks
	field          string
	max            int
	tooMany        string
	invalidID      string
	notFoundForPet string
}

var (
	diseaseLinkKind = linkKind{
		links:          database.VetVisitDiseaseLinks,
		field:          "disease_ids",
		max:            models.VetPassportMaxDiseaseLinks,
		tooMany:        tooManyDiseasesMessage,
		invalidID:      "Некорректный ID болезни",
		notFoundForPet: "Связанная болезнь не найдена у питомца",
	}
	allergyLinkKind = linkKind{
		links:          database.VetVisitAllergyLinks,
		field:          "allergy_ids",
		max:            models.VetPassportMaxAllergyLinks,
		tooMany:        tooManyAllergiesMessage,
		invalidID:      "Некорректный ID аллергии",
		notFoundForPet: "Связанная аллергия не найдена у питомца",
	}
)

// parseIDs разбирает список связей: не более max различных UUID. Непустое msg —
// текст ответа 400.
func (k linkKind) parseIDs(raw []string) (ids []uuid.UUID, msg string) {
	if len(raw) > k.max {
		return nil, k.tooMany
	}
	ids = make([]uuid.UUID, 0, len(raw))
	seen := make(map[uuid.UUID]bool, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, k.invalidID
		}
		if seen[id] {
			return nil, "Поле " + k.field + " не должно содержать повторяющихся значений"
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, ""
}

// ensureOfPet проверяет, что все ids — неудалённые записи питомца.
func (k linkKind) ensureOfPet(exec database.Executor, petID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	count, err := k.links.CountPetTargetsWith(exec, petID, ids)
	if err != nil {
		return err
	}
	if count != len(ids) {
		return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, k.notFoundForPet)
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
