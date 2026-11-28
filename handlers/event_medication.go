package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"

	"github.com/google/uuid"
)

// Ссылка события на лекарство (event.medication_id): факт приёма
// (type=medication, питомец — ровно питомец лекарства) либо покупка лекарства
// (type=purchase, value.category=medicines, питомец лекарства среди питомцев
// покупки). Связь переживает удаление лекарства.

const purchaseCategoryMedicines = "medicines"

// eventMedicationAllowed сообщает, допускают ли тип, значение и питомцы
// события связь с лекарством питомца medicationPetID.
func eventMedicationAllowed(eventType string, value json.RawMessage, petIDs []uuid.UUID, medicationPetID uuid.UUID) bool {
	switch eventType {
	case "medication":
		return len(petIDs) == 1 && petIDs[0] == medicationPetID
	case "purchase":
		var purchase struct {
			Category string `json:"category"`
		}
		if err := json.Unmarshal(value, &purchase); err != nil || purchase.Category != purchaseCategoryMedicines {
			return false
		}
		for _, id := range petIDs {
			if id == medicationPetID {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// resolveEventMedication проверяет medication_id создаваемого события и
// возвращает значение для вставки. Лекарство должно существовать и не быть
// удалено; нарушение — reminderHTTPError 400. petIDs уже проверены на доступ,
// поэтому чужое лекарство отсекается правилом о питомцах.
func resolveEventMedication(exec database.Executor, requested *string, eventType string, value json.RawMessage, petIDs []uuid.UUID) (uuid.NullUUID, error) {
	if requested == nil || *requested == "" {
		return uuid.NullUUID{}, nil
	}
	bad := newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR,
		"Поле medication_id не соответствует типу, категории или питомцам события")
	medicationID, err := uuid.Parse(*requested)
	if err != nil {
		return uuid.NullUUID{}, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат medication_id")
	}
	medication, err := database.GetMedicationByIDWith(exec, medicationID, false)
	if err == sql.ErrNoRows {
		return uuid.NullUUID{}, bad
	}
	if err != nil {
		return uuid.NullUUID{}, err
	}
	if !eventMedicationAllowed(eventType, value, petIDs, medication.PetID) {
		return uuid.NullUUID{}, bad
	}
	return uuid.NullUUID{UUID: medicationID, Valid: true}, nil
}

// dropDisallowedEventMedication снимает связь с лекарством, если после
// изменения тип, категория или питомцы события её не допускают (это не
// ошибка). Питомец лекарства берётся и у удалённого лекарства: связь
// переживает его удаление.
func dropDisallowedEventMedication(exec database.Executor, event models.EventDB, eventType string, value json.RawMessage, petIDs []uuid.UUID) error {
	if !event.MedicationID.Valid {
		return nil
	}
	medicationPetID, err := database.GetMedicationPetIDIncludingDeletedWith(exec, event.MedicationID.UUID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if eventMedicationAllowed(eventType, value, petIDs, medicationPetID) {
		return nil
	}
	return database.SetEventMedicationWith(exec, event.ID, uuid.NullUUID{})
}

// nullUUIDString — nullable-ссылка ответа API.
func nullUUIDString(id uuid.NullUUID) *string {
	if !id.Valid {
		return nil
	}
	s := id.UUID.String()
	return &s
}

// importEventMedicationAllowed — eventMedicationAllowed для события переноса,
// где питомцы заданы локальными идентификаторами.
func importEventMedicationAllowed(event models.ImportLocalDataEvent, medicationPetLocalID string) bool {
	// Локальные идентификаторы сопоставляются с временными uuid: правилу важно
	// только совпадение питомцев.
	ids := make(map[string]uuid.UUID, len(event.PetLocalIDs)+1)
	idOf := func(localID string) uuid.UUID {
		if id, ok := ids[localID]; ok {
			return id
		}
		ids[localID] = uuid.New()
		return ids[localID]
	}
	petIDs := make([]uuid.UUID, 0, len(event.PetLocalIDs))
	for _, localID := range event.PetLocalIDs {
		petIDs = append(petIDs, idOf(localID))
	}
	return eventMedicationAllowed(event.Type, event.Value, petIDs, idOf(medicationPetLocalID))
}
