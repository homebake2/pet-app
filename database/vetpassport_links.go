// Связи записей Ветпаспорта: болезни визита (vet_visit_disease) и лекарства
// (medication_disease). Связь с мягко удалённой записью не отдаётся и не
// трогается заменой набора: она снова действует, если запись восстановить.
package database

import (
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// DiseaseLinks описывает таблицу связи записи с болезнями. Значения задаются
// только константами этого пакета, поэтому подстановка в SQL безопасна.
type DiseaseLinks struct {
	table       string
	ownerColumn string
}

var (
	VetVisitDiseaseLinks   = DiseaseLinks{table: "vet_visit_disease", ownerColumn: "vet_visit_id"}
	MedicationDiseaseLinks = DiseaseLinks{table: "medication_disease", ownerColumn: "medication_id"}
)

// InsertWith добавляет связи записи с болезнями.
func (l DiseaseLinks) InsertWith(exec dbExecutor, ownerID uuid.UUID, diseaseIDs []uuid.UUID) error {
	if len(diseaseIDs) == 0 {
		return nil
	}
	_, err := exec.Exec(`
		INSERT INTO `+l.table+` (`+l.ownerColumn+`, disease_id)
		SELECT $1, t.disease_id FROM unnest($2::uuid[]) AS t(disease_id)
		ON CONFLICT DO NOTHING
	`, ownerID, pq.Array(diseaseIDs))
	return err
}

// ReplaceVisibleWith приводит видимые связи записи к набору diseaseIDs.
func (l DiseaseLinks) ReplaceVisibleWith(exec dbExecutor, ownerID uuid.UUID, diseaseIDs []uuid.UUID) error {
	if _, err := exec.Exec(`
		DELETE FROM `+l.table+` link
		USING disease d
		WHERE link.`+l.ownerColumn+` = $1
		  AND d.id = link.disease_id
		  AND d.deleted_at IS NULL
		  AND NOT (link.disease_id = ANY($2::uuid[]))
	`, ownerID, pq.Array(diseaseIDs)); err != nil {
		return err
	}
	return l.InsertWith(exec, ownerID, diseaseIDs)
}

// VisibleWith возвращает неудалённые болезни записей ownerIDs в порядке
// списка болезней (дата диагноза по убыванию).
func (l DiseaseLinks) VisibleWith(exec dbExecutor, ownerIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	result := make(map[uuid.UUID][]uuid.UUID, len(ownerIDs))
	if len(ownerIDs) == 0 {
		return result, nil
	}
	rows, err := exec.Query(`
		SELECT link.`+l.ownerColumn+`, d.id
		FROM `+l.table+` link
		JOIN disease d ON d.id = link.disease_id AND d.deleted_at IS NULL
		WHERE link.`+l.ownerColumn+` = ANY($1)
		ORDER BY link.`+l.ownerColumn+`, d.diagnosed_date DESC, d.created_at DESC, d.id
	`, pq.Array(ownerIDs))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ownerID, diseaseID uuid.UUID
		if err := rows.Scan(&ownerID, &diseaseID); err != nil {
			return nil, err
		}
		result[ownerID] = append(result[ownerID], diseaseID)
	}
	return result, rows.Err()
}

// CountPetDiseasesWith возвращает, сколько из diseaseIDs — неудалённые болезни
// питомца petID.
func CountPetDiseasesWith(exec dbExecutor, petID uuid.UUID, diseaseIDs []uuid.UUID) (int, error) {
	var count int
	err := exec.QueryRow(`
		SELECT COUNT(*) FROM disease WHERE id = ANY($1) AND pet_id = $2 AND deleted_at IS NULL
	`, pq.Array(diseaseIDs), petID).Scan(&count)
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
