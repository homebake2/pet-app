//go:build integration

package integration

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type linkedIDs struct {
	DiseaseIDs []string `json:"disease_ids"`
	AllergyIDs []string `json:"allergy_ids"`
}

func getLinkedIDs(t *testing.T, token, path string) linkedIDs {
	t.Helper()
	resp := expectStatus(t, http.StatusOK, http.MethodGet, path, nil, token)
	var body linkedIDs
	resp.decode(t, &body)
	return body
}

func createAllergy(t *testing.T, token, petID, allergen string) string {
	t.Helper()
	return createRecord(t, token, "/pet/"+petID+"/allergies", map[string]any{"allergen": allergen, "severity": "mild"})
}

// Аллергии связываются с визитом и лекарством по тем же правилам, что болезни.
func TestVetpassport_AllergyLinks(t *testing.T) {
	resetDB(t)
	owner := newTransferUser(t, "Владелец")
	cat := createPet(t, owner.token, "Барсик")
	other := createPet(t, owner.token, "Мурка")
	chicken := createAllergy(t, owner.token, cat, "Курица")
	pollen := createAllergy(t, owner.token, cat, "Пыльца")
	foreign := createAllergy(t, owner.token, other, "Рыба")

	visit := createVisit(t, owner.token, cat, map[string]any{
		"visit_date": "2024-03-01", "reason": "Зуд", "allergy_ids": []string{chicken},
		"follow_up": map[string]any{"visit_date": futureDate(10)},
	})
	medicationBody := medicationRequest("2024-04-01", "", "08:00")
	medicationBody["allergy_ids"] = []string{chicken, pollen}
	medication := createMedication(t, owner.token, cat, medicationBody)

	visitPath := "/vet-visits/" + visit
	medicationPath := "/medications/" + medication + "?tz=UTC"
	require.Equal(t, []string{chicken}, getLinkedIDs(t, owner.token, visitPath).AllergyIDs)
	require.ElementsMatch(t, []string{chicken, pollen}, getLinkedIDs(t, owner.token, medicationPath).AllergyIDs)
	require.Empty(t, getLinkedIDs(t, owner.token, medicationPath).DiseaseIDs)

	// Повторный визит наследует аллергии исходного.
	require.Equal(t, 2, countRows(t, `SELECT COUNT(*) FROM vet_visit_allergy WHERE allergy_id = $1`, chicken))

	// Запрос без allergy_ids, как у старых клиентов, связи не меняет.
	patchVisit(t, http.StatusNoContent, owner.token, visit, map[string]any{"note": "x"})
	expectStatus(t, http.StatusNoContent, http.MethodPatch, medicationPath, map[string]any{"note": "x"}, owner.token)
	require.Equal(t, []string{chicken}, getLinkedIDs(t, owner.token, visitPath).AllergyIDs)
	require.Len(t, getLinkedIDs(t, owner.token, medicationPath).AllergyIDs, 2)

	// Аллергия другого питомца не связывается.
	patchVisit(t, http.StatusBadRequest, owner.token, visit, map[string]any{"allergy_ids": []string{foreign}})
	expectStatus(t, http.StatusBadRequest, http.MethodPatch, medicationPath, map[string]any{"allergy_ids": []string{foreign}}, owner.token)

	// Удалённая аллергия не отдаётся и не стирается заменой набора.
	expectStatus(t, http.StatusNoContent, http.MethodDelete, "/allergies/"+pollen, nil, owner.token)
	require.Equal(t, []string{chicken}, getLinkedIDs(t, owner.token, medicationPath).AllergyIDs)
	expectStatus(t, http.StatusNoContent, http.MethodPatch, medicationPath, map[string]any{"allergy_ids": []string{}}, owner.token)
	require.Empty(t, getLinkedIDs(t, owner.token, medicationPath).AllergyIDs)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM medication_allergy WHERE medication_id = $1`, medication))

	patchVisit(t, http.StatusNoContent, owner.token, visit, map[string]any{"allergy_ids": []string{}})
	require.Empty(t, getLinkedIDs(t, owner.token, visitPath).AllergyIDs)
}

func TestImportLocalData_AllergyLinks(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "correct-password")
	token := tokens.AccessToken

	body := vetpassportImportBody()
	body["allergies"] = []map[string]any{{"local_id": "chicken", "pet_local_id": "cat", "allergen": "Курица", "severity": "mild"}}
	body["vet_visits"].([]map[string]any)[1]["allergy_local_ids"] = []string{"chicken"}
	body["medications"].([]map[string]any)[0]["allergy_local_ids"] = []string{"chicken"}

	resp := doRequest(t, http.MethodPost, "/import/local-data", body, token,
		map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusOK, resp.status, "%s", resp.body)
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM vet_visit_allergy`))
	require.Equal(t, 1, countRows(t, `SELECT COUNT(*) FROM medication_allergy`))

	body["medications"].([]map[string]any)[0]["allergy_local_ids"] = []string{"nope"}
	resp = doUnvalidatedRequest(t, http.MethodPost, "/import/local-data", body, token,
		map[string]string{"Idempotency-Key": uuid.NewString()})
	require.Equalf(t, http.StatusBadRequest, resp.status, "%s", resp.body)
}
