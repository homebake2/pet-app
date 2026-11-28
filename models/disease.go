package models

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Лимиты длины текстовых полей заболевания в символах.
const (
	DiseaseNameMaxLen = 100
	DiseaseNoteMaxLen = 1000
)

// Значения DiseaseStatusEnum.
const (
	DiseaseStatusActive    = "active"
	DiseaseStatusRemission = "remission"
	DiseaseStatusCured     = "cured"
)

// IsValidDiseaseStatus проверяет значение DiseaseStatusEnum.
func IsValidDiseaseStatus(v string) bool {
	switch v {
	case DiseaseStatusActive, DiseaseStatusRemission, DiseaseStatusCured:
		return true
	default:
		return false
	}
}

// DiseaseDB — строка disease.
type DiseaseDB struct {
	ID            uuid.UUID
	PetID         uuid.UUID
	Name          string
	DiagnosedDate time.Time
	Status        string
	IsChronic     bool
	// ResolvedDate — дата выздоровления; задана только при status = cured.
	ResolvedDate sql.NullTime
	Note         sql.NullString
	DeletedAt    sql.NullTime
}

// DiseaseStateChange — запись истории состояний: состояние и дата, с которой
// оно действует.
type DiseaseStateChange struct {
	Status string `json:"status"`
	Date   string `json:"date"`
}

// CreateDiseaseRequest — тело POST /pet/{id}/diseases.
type CreateDiseaseRequest struct {
	Name          string  `json:"name"`
	DiagnosedDate string  `json:"diagnosed_date"`
	Status        string  `json:"status"`
	IsChronic     *bool   `json:"is_chronic,omitempty"`
	ResolvedDate  *string `json:"resolved_date,omitempty"`
	// StatusDate — дата первой записи истории; по умолчанию diagnosed_date.
	StatusDate *string `json:"status_date,omitempty"`
	Note       *string `json:"note,omitempty"`
}

// UpdateDiseaseRequest — тело PATCH /diseases/{id}. ResolvedDate "" очищает.
type UpdateDiseaseRequest struct {
	Name          *string `json:"name,omitempty"`
	DiagnosedDate *string `json:"diagnosed_date,omitempty"`
	Status        *string `json:"status,omitempty"`
	IsChronic     *bool   `json:"is_chronic,omitempty"`
	ResolvedDate  *string `json:"resolved_date,omitempty"`
	// StatusDate — дата изменения состояния по календарю пользователя;
	// обязательна, если status меняется.
	StatusDate *string `json:"status_date,omitempty"`
	Note       *string `json:"note,omitempty"`
}

type DiseaseResponse struct {
	ID            string               `json:"id"`
	PetID         string               `json:"pet_id"`
	Name          string               `json:"name"`
	DiagnosedDate string               `json:"diagnosed_date"`
	Status        string               `json:"status"`
	IsChronic     bool                 `json:"is_chronic"`
	ResolvedDate  *string              `json:"resolved_date"`
	History       []DiseaseStateChange `json:"history"`
	Note          *string              `json:"note,omitempty"`
	FilesCount    int                  `json:"files_count"`
	// Author — пользователь, создавший запись; null, пока питомцем пользуется
	// один человек.
	Author *EventAuthor `json:"author"`
}

type DiseaseListResponse struct {
	Items []DiseaseResponse `json:"items"`
}

type DiseaseDetailResponse struct {
	DiseaseResponse
	Files []EventFileItem `json:"files"`
}
