// Связи записей Ветпаспорта: болезни и аллергии визита (vet_visit_disease,
// vet_visit_allergy) и лекарства (medication_disease, medication_allergy).
// Связь с мягко удалённой записью не отдаётся и не трогается заменой набора:
// она снова действует, если запись восстановить.
package database

import (
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// RecordLinks описывает таблицу связи записи с болезнями или аллергиями.
// Значения задаются только константами этого пакета, поэтому подстановка в SQL
// безопасна.
type RecordLinks struct {
	table        string
	ownerColumn  string
	targetTable  string
	targetColumn string
	// targetOrder — порядок связанных записей, как в их списке (псевдоним t).
	targetOrder string
}

const (
	diseaseListOrder = "t.diagnosed_date DESC, t.created_at DESC, t.id"
	allergyListOrder = "t.created_at DESC, t.id"
)

var (
	VetVisitDiseaseLinks   = RecordLinks{"vet_visit_disease", "vet_visit_id", "disease", "disease_id", diseaseListOrder}
	MedicationDiseaseLinks = RecordLinks{"medication_disease", "medication_id", "disease", "disease_id", diseaseListOrder}
	VetVisitAllergyLinks   = RecordLinks{"vet_visit_allergy", "vet_visit_id", "allergy", "allergy_id", allergyListOrder}
	MedicationAllergyLinks = RecordLinks{"medication_allergy", "medication_id", "allergy", "allergy_id", allergyListOrder}
)

// InsertWith добавляет связи записи.
func (l RecordLinks) InsertWith(exec dbExecutor, ownerID uuid.UUID, targetIDs []uuid.UUID) error {
	if len(targetIDs) == 0 {
		return nil
	}
	_, err := exec.Exec(`
		INSERT INTO `+l.table+` (`+l.ownerColumn+`, `+l.targetColumn+`)
		SELECT $1, ids.id FROM unnest($2::uuid[]) AS ids(id)
		ON CONFLICT DO NOTHING
	`, ownerID, pq.Array(targetIDs))
	return err
}

// ReplaceVisibleWith приводит видимые связи записи к набору targetIDs.
func (l RecordLinks) ReplaceVisibleWith(exec dbExecutor, ownerID uuid.UUID, targetIDs []uuid.UUID) error {
	if _, err := exec.Exec(`
		DELETE FROM `+l.table+` link
		USING `+l.targetTable+` t
		WHERE link.`+l.ownerColumn+` = $1
		  AND t.id = link.`+l.targetColumn+`
		  AND t.deleted_at IS NULL
		  AND NOT (link.`+l.targetColumn+` = ANY($2::uuid[]))
	`, ownerID, pq.Array(targetIDs)); err != nil {
		return err
	}
	return l.InsertWith(exec, ownerID, targetIDs)
}

// VisibleWith возвращает неудалённые связанные записи ownerIDs в порядке их
// списка.
func (l RecordLinks) VisibleWith(exec dbExecutor, ownerIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	result := make(map[uuid.UUID][]uuid.UUID, len(ownerIDs))
	if len(ownerIDs) == 0 {
		return result, nil
	}
	rows, err := exec.Query(`
		SELECT link.`+l.ownerColumn+`, t.id
		FROM `+l.table+` link
		JOIN `+l.targetTable+` t ON t.id = link.`+l.targetColumn+` AND t.deleted_at IS NULL
		WHERE link.`+l.ownerColumn+` = ANY($1)
		ORDER BY link.`+l.ownerColumn+`, `+l.targetOrder+`
	`, pq.Array(ownerIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ownerID, targetID uuid.UUID
		if err := rows.Scan(&ownerID, &targetID); err != nil {
			return nil, err
		}
		result[ownerID] = append(result[ownerID], targetID)
	}
	return result, rows.Err()
}

// CountPetTargetsWith возвращает, сколько из ids — неудалённые записи питомца
// petID того вида, с которым связывает l.
func (l RecordLinks) CountPetTargetsWith(exec dbExecutor, petID uuid.UUID, ids []uuid.UUID) (int, error) {
	var count int
	err := exec.QueryRow(`
		SELECT COUNT(*) FROM `+l.targetTable+` WHERE id = ANY($1) AND pet_id = $2 AND deleted_at IS NULL
	`, pq.Array(ids), petID).Scan(&count)
	return count, err
}

// FindLinkedDiseaseWith ищет среди видимых болезней визита болезнь с тем же
// названием и датой диагноза; found=false — такой нет.
func FindLinkedDiseaseWith(exec dbExecutor, visitID uuid.UUID, name string, diagnosedDate any) (id uuid.UUID, found bool, err error) {
	rows, err := exec.Query(`
		SELECT d.id FROM vet_visit_disease link
		JOIN disease d ON d.id = link.disease_id AND d.deleted_at IS NULL
		WHERE link.vet_visit_id = $1 AND d.name = $2 AND d.diagnosed_date = $3
		ORDER BY d.created_at LIMIT 1
	`, visitID, name, diagnosedDate)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return uuid.Nil, false, err
		}
		found = true
	}
	return id, found, rows.Err()
}

// IsPetVetVisitWith сообщает, что visitID — неудалённый визит питомца petID.
func IsPetVetVisitWith(exec dbExecutor, petID, visitID uuid.UUID) (bool, error) {
	var exists bool
	err := exec.QueryRow(`
		SELECT EXISTS (SELECT 1 FROM vet_visit WHERE id = $1 AND pet_id = $2 AND deleted_at IS NULL)
	`, visitID, petID).Scan(&exists)
	return exists, err
}
