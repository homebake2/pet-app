//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVetPassport_DetailGetReturnsFiles проверяет GET /{entity}/{id} для всех
// пяти сущностей Ветпаспорта: ответ валиден по спеке, `files` — пустой массив
// без файлов, а чужой пользователь получает 404.
func TestVetPassport_DetailGetReturnsFiles(t *testing.T) {
	resetDB(t)
	owner := registerUser(t, uniqueLogin(t), "correct-password")
	stranger := registerUser(t, uniqueLogin(t), "correct-password")
	petID := createPet(t, owner.AccessToken, "Барсик")

	create := func(path string, body map[string]any) string {
		resp := doRequest(t, http.MethodPost, path, body, owner.AccessToken)
		require.Equalf(t, http.StatusCreated, resp.status, "%s", resp.body)
		var created idResponse
		resp.decode(t, &created)
		return created.ID
	}
	cases := []struct {
		name string
		path string
		id   string
	}{
		{"vaccination", "/vaccinations/", create("/pet/"+petID+"/vaccinations?tz=UTC", map[string]any{"name": "Rabies", "administered_date": "2024-01-01"})},
		{"disease", "/diseases/", create("/pet/"+petID+"/diseases", map[string]any{"name": "Diabetes", "diagnosed_date": "2024-01-01", "status": "active"})},
		{"vet visit", "/vet-visits/", create("/pet/"+petID+"/vet-visits", map[string]any{"visit_date": "2024-01-01", "reason": "Checkup"})},
		{"allergy", "/allergies/", create("/pet/"+petID+"/allergies", map[string]any{"allergen": "Pollen", "severity": "mild"})},
		{"medication", "/medications/", create("/pet/"+petID+"/medications?tz=UTC", map[string]any{"name": "Amoxicillin", "dosage": "1 tablet", "frequency_type": "as_needed"})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := doRequest(t, http.MethodGet, tc.path+tc.id+"?tz=UTC", nil, owner.AccessToken)
			require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
			var body struct {
				ID         string          `json:"id"`
				FilesCount int             `json:"files_count"`
				Files      []eventFileItem `json:"files"`
			}
			resp.decode(t, &body)
			require.Equal(t, tc.id, body.ID)
			require.NotNil(t, body.Files)
			require.Empty(t, body.Files)
			require.Zero(t, body.FilesCount)

			foreign := doRequest(t, http.MethodGet, tc.path+tc.id+"?tz=UTC", nil, stranger.AccessToken)
			require.Equal(t, http.StatusNotFound, foreign.status)
		})
	}
}

// TestDisease_DetailGetListsUploadedFiles: подтверждённый файл заболевания
// появляется в `files` детального ответа и в `files_count`.
func TestDisease_DetailGetListsUploadedFiles(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	createResp := doRequest(t, http.MethodPost, "/pet/"+petID+"/diseases", map[string]any{
		"name": "Diabetes", "diagnosed_date": "2024-01-01", "status": "active",
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusCreated, createResp.status, "%s", createResp.body)
	var created idResponse
	createResp.decode(t, &created)

	filename := "analysis.pdf"
	upload := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type": "disease_file", "owner_id": created.ID, "content_type": "application/pdf", "filename": filename,
	}, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, upload.status, "%s", upload.body)
	var up uploadURLResponse
	upload.decode(t, &up)
	complete := doRequest(t, http.MethodPost, "/files/"+up.FileID+"/complete", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, complete.status, "%s", complete.body)

	resp := doRequest(t, http.MethodGet, "/diseases/"+created.ID, nil, tokens.AccessToken)
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	var body struct {
		FilesCount int             `json:"files_count"`
		Files      []eventFileItem `json:"files"`
	}
	resp.decode(t, &body)
	require.Equal(t, 1, body.FilesCount)
	require.Len(t, body.Files, 1)
	require.Equal(t, up.FileID, body.Files[0].FileID)
	require.NotNil(t, body.Files[0].Filename)
	require.Equal(t, filename, *body.Files[0].Filename)
	require.NotEmpty(t, body.Files[0].URL)
}
