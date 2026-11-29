package database

import (
	"database/sql"

	"github.com/google/uuid"
)

// VetpassportFileRow — подтверждённый файл записи Ветпаспорта вместе с
// описанием этой записи.
type VetpassportFileRow struct {
	FileID      uuid.UUID
	ObjectKey   string
	ContentType string
	Filename    sql.NullString
	RecordType  string
	RecordID    uuid.UUID
	RecordTitle string
	// RecordDate — основная дата записи; не задана, если её нет.
	RecordDate sql.NullTime
}

// ListVetpassportFiles возвращает файлы всех неудалённых записей Ветпаспорта
// питомца: по основной дате записи по убыванию (записи без даты в конце),
// внутри записи — по position.
func ListVetpassportFiles(petID uuid.UUID) ([]VetpassportFileRow, error) {
	rows, err := DB.Query(`
		SELECT f.id, f.object_key, f.content_type, f.filename, r.record_type, r.id, r.title, r.record_date
		FROM (
			SELECT 'vaccination' AS record_type, 'vaccination_file' AS owner_type, id, name AS title,
			       COALESCE(administered_date, scheduled_date) AS record_date, created_at
			FROM vaccination WHERE pet_id = $1 AND deleted_at IS NULL
			UNION ALL
			SELECT 'disease', 'disease_file', id, name, diagnosed_date, created_at
			FROM disease WHERE pet_id = $1 AND deleted_at IS NULL
			UNION ALL
			SELECT 'vet_visit', 'vet_visit_file', id, reason, visit_date, created_at
			FROM vet_visit WHERE pet_id = $1 AND deleted_at IS NULL
			UNION ALL
			SELECT 'allergy', 'allergy_file', id, allergen, detected_date, created_at
			FROM allergy WHERE pet_id = $1 AND deleted_at IS NULL
			UNION ALL
			SELECT 'medication', 'medication_file', id, name, start_date, created_at
			FROM medication WHERE pet_id = $1 AND deleted_at IS NULL
		) r
		JOIN file f ON f.owner_type = r.owner_type AND f.owner_id = r.id AND f.confirmed_at IS NOT NULL
		ORDER BY r.record_date DESC NULLS LAST, r.created_at DESC, r.id, f.position, f.id
	`, petID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []VetpassportFileRow
	for rows.Next() {
		var row VetpassportFileRow
		if err := rows.Scan(&row.FileID, &row.ObjectKey, &row.ContentType, &row.Filename,
			&row.RecordType, &row.RecordID, &row.RecordTitle, &row.RecordDate); err != nil {
			return nil, err
		}
		items = append(items, row)
	}
	return items, rows.Err()
}
