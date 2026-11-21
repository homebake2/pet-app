//go:build integration

// Сквозной сценарий generic-механизма файлов сущностей на его первом
// конкретном подключении — фотографиям питомца (owner_type = "pet_photo",
// кардинальность «до 5», операция «сделать первой»).
package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type uploadURLResponse struct {
	FileID      string `json:"file_id"`
	UploadURL   string `json:"upload_url"`
	ContentType string `json:"content_type"`
	ExpiresIn   int    `json:"expires_in"`
}

type petPhotoItem struct {
	FileID string `json:"file_id"`
	URL    string `json:"url"`
}

type petPhotoFields struct {
	PhotoURL *string        `json:"photo_url"`
	Photos   []petPhotoItem `json:"photos"`
}

// requestPetPhotoUploadURL запрашивает presigned PUT URL для owner_type =
// "pet_photo" и данного питомца.
func requestPetPhotoUploadURL(t *testing.T, token, petID, contentType string) uploadURLResponse {
	t.Helper()
	resp := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type":   "pet_photo",
		"owner_id":     petID,
		"content_type": contentType,
	}, token)
	require.Equalf(t, http.StatusOK, resp.status, "upload-url не удался: %s", resp.body)
	var out uploadURLResponse
	resp.decode(t, &out)
	require.NotEmpty(t, out.FileID)
	require.NotEmpty(t, out.UploadURL)
	return out
}

// addPetPhoto загружает (upload-url + complete?placement=append) одну
// фотографию питомца в конец порядка и возвращает её file_id.
func addPetPhoto(t *testing.T, token, petID string) string {
	t.Helper()
	upload := requestPetPhotoUploadURL(t, token, petID, "image/jpeg")
	complete := doRequest(t, http.MethodPost, "/files/"+upload.FileID+"/complete?placement=append", nil, token)
	require.Equalf(t, http.StatusNoContent, complete.status, "complete не удался: %s", complete.body)
	return upload.FileID
}

// replacePetPhoto загружает фотографию без placement (поведение старых
// клиентов: replace_main) и возвращает её file_id.
func replacePetPhoto(t *testing.T, token, petID string) string {
	t.Helper()
	upload := requestPetPhotoUploadURL(t, token, petID, "image/jpeg")
	complete := doRequest(t, http.MethodPost, "/files/"+upload.FileID+"/complete", nil, token)
	require.Equalf(t, http.StatusNoContent, complete.status, "complete не удался: %s", complete.body)
	return upload.FileID
}

// Старый клиент: complete без placement заменяет основную фотографию,
// остальные сохраняются, 409 не бывает; photo_file_id (deprecated) указывает
// на основную и годится для DELETE /files/{file_id}.
func TestFilesComplete_PetPhoto_DefaultReplacesMain(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	legacyFileID := func() *string {
		resp := doRequest(t, http.MethodGet, "/pet/"+petID, nil, tokens.AccessToken)
		require.Equal(t, http.StatusOK, resp.status)
		var pet struct {
			PhotoFileID *string `json:"photo_file_id"`
		}
		resp.decode(t, &pet)
		return pet.PhotoFileID
	}
	require.Nil(t, legacyFileID())

	// Нет фотографий — новая становится первой.
	p1 := replacePetPhoto(t, tokens.AccessToken, petID)
	require.Equal(t, []string{p1}, petPhotoIDs(getPetPhotos(t, tokens.AccessToken, petID).Photos))
	require.Equal(t, p1, *legacyFileID())

	// Одна фотография — заменяется; старая строка удалена.
	p2 := replacePetPhoto(t, tokens.AccessToken, petID)
	require.Equal(t, []string{p2}, petPhotoIDs(getPetPhotos(t, tokens.AccessToken, petID).Photos))
	require.Equal(t, http.StatusNotFound, doRequest(t, http.MethodDelete, "/files/"+p1, nil, tokens.AccessToken).status)

	// Несколько фотографий — заменяется только первая, остальные не тронуты.
	b := addPetPhoto(t, tokens.AccessToken, petID)
	c := addPetPhoto(t, tokens.AccessToken, petID)
	p3 := replacePetPhoto(t, tokens.AccessToken, petID)
	require.Equal(t, []string{p3, b, c}, petPhotoIDs(getPetPhotos(t, tokens.AccessToken, petID).Photos))

	// При полных пяти фотографиях replace_main всё равно успешен (409 нет).
	d := addPetPhoto(t, tokens.AccessToken, petID)
	e := addPetPhoto(t, tokens.AccessToken, petID)
	require.Len(t, getPetPhotos(t, tokens.AccessToken, petID).Photos, 5)
	p4 := replacePetPhoto(t, tokens.AccessToken, petID)
	require.Equal(t, []string{p4, b, c, d, e}, petPhotoIDs(getPetPhotos(t, tokens.AccessToken, petID).Photos))

	// Удаление по photo_file_id работает.
	require.Equal(t, p4, *legacyFileID())
	del := doRequest(t, http.MethodDelete, "/files/"+*legacyFileID(), nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, del.status)
	require.Equal(t, []string{b, c, d, e}, petPhotoIDs(getPetPhotos(t, tokens.AccessToken, petID).Photos))
}

func TestFilesComplete_PetPhoto_UnknownPlacement400(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	upload := requestPetPhotoUploadURL(t, tokens.AccessToken, petID, "image/jpeg")
	resp := doUnvalidatedRequest(t, http.MethodPost, "/files/"+upload.FileID+"/complete?placement=bogus", nil, tokens.AccessToken)
	require.Equal(t, http.StatusBadRequest, resp.status)
	require.Empty(t, getPetPhotos(t, tokens.AccessToken, petID).Photos)
}

func getPetPhotos(t *testing.T, token, petID string) petPhotoFields {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/pet/"+petID, nil, token)
	require.Equal(t, http.StatusOK, resp.status)
	var pet petPhotoFields
	resp.decode(t, &pet)
	return pet
}

func petPhotoIDs(photos []petPhotoItem) []string {
	ids := make([]string, 0, len(photos))
	for _, photo := range photos {
		ids = append(ids, photo.FileID)
	}
	return ids
}

// listPhotoURL возвращает photo_url питомца petID из GET /pet.
func listPhotoURL(t *testing.T, token, petID string) *string {
	t.Helper()
	resp := doRequest(t, http.MethodGet, "/pet", nil, token)
	require.Equal(t, http.StatusOK, resp.status)
	var list struct {
		Items []struct {
			ID       string  `json:"id"`
			PhotoURL *string `json:"photo_url"`
		} `json:"items"`
	}
	resp.decode(t, &list)
	for _, item := range list.Items {
		if item.ID == petID {
			return item.PhotoURL
		}
	}
	require.Failf(t, "питомец не найден в списке", "pet %s", petID)
	return nil
}

func TestFilesUploadCompleteDelete_PetPhotoFullFlow(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	// Изначально фотографий нет: photos пустой, photo_url null.
	pet := getPetPhotos(t, tokens.AccessToken, petID)
	require.Nil(t, pet.PhotoURL)
	require.NotNil(t, pet.Photos)
	require.Empty(t, pet.Photos)
	require.Nil(t, listPhotoURL(t, tokens.AccessToken, petID))

	// Две фотографии подтверждаются в порядке загрузки (новая — в конец).
	first := addPetPhoto(t, tokens.AccessToken, petID)
	second := addPetPhoto(t, tokens.AccessToken, petID)

	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{first, second}, petPhotoIDs(pet.Photos))
	require.NotNil(t, pet.PhotoURL)
	require.Equal(t, pet.Photos[0].URL, *pet.PhotoURL)
	require.NotNil(t, listPhotoURL(t, tokens.AccessToken, petID))

	// Удаление основной делает основной следующую по порядку.
	deleteFirst := doRequest(t, http.MethodDelete, "/files/"+first, nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, deleteFirst.status, "delete не удался: %s", deleteFirst.body)

	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{second}, petPhotoIDs(pet.Photos))
	require.NotNil(t, pet.PhotoURL)
	require.Equal(t, pet.Photos[0].URL, *pet.PhotoURL)
	require.NotNil(t, listPhotoURL(t, tokens.AccessToken, petID))

	// Повторный DELETE того же file_id — идемпотентный 404 («уже удалено»).
	deleteAgain := doRequest(t, http.MethodDelete, "/files/"+first, nil, tokens.AccessToken)
	require.Equal(t, http.StatusNotFound, deleteAgain.status)

	// Удаление единственной — основной нет.
	deleteLast := doRequest(t, http.MethodDelete, "/files/"+second, nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, deleteLast.status)

	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Nil(t, pet.PhotoURL)
	require.Empty(t, pet.Photos)
	require.Nil(t, listPhotoURL(t, tokens.AccessToken, petID))
}

func TestFilesComplete_PetPhoto_LimitFive409(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	ids := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		ids = append(ids, addPetPhoto(t, tokens.AccessToken, petID))
	}

	sixth := requestPetPhotoUploadURL(t, tokens.AccessToken, petID, "image/jpeg")
	sixthComplete := doRequest(t, http.MethodPost, "/files/"+sixth.FileID+"/complete?placement=append", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusConflict, sixthComplete.status, "%s", sixthComplete.body)

	pet := getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, ids, petPhotoIDs(pet.Photos))

	// После удаления одной шестая подтверждается и встаёт в конец.
	deleteResp := doRequest(t, http.MethodDelete, "/files/"+ids[2], nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, deleteResp.status)
	retry := doRequest(t, http.MethodPost, "/files/"+sixth.FileID+"/complete?placement=append", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, retry.status, "%s", retry.body)

	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{ids[0], ids[1], ids[3], ids[4], sixth.FileID}, petPhotoIDs(pet.Photos))
}

func TestFilesMakeFirst_PetPhoto(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	a := addPetPhoto(t, tokens.AccessToken, petID)
	b := addPetPhoto(t, tokens.AccessToken, petID)
	c := addPetPhoto(t, tokens.AccessToken, petID)

	// Третья становится первой, остальные сохраняют относительный порядок.
	resp := doRequest(t, http.MethodPost, "/files/"+c+"/make-first", nil, tokens.AccessToken)
	require.Equalf(t, http.StatusNoContent, resp.status, "%s", resp.body)

	pet := getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{c, a, b}, petPhotoIDs(pet.Photos))
	require.NotNil(t, pet.PhotoURL)
	require.Equal(t, pet.Photos[0].URL, *pet.PhotoURL)

	// Идемпотентно для уже первой.
	again := doRequest(t, http.MethodPost, "/files/"+c+"/make-first", nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, again.status)
	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{c, a, b}, petPhotoIDs(pet.Photos))

	// Средняя становится первой.
	resp = doRequest(t, http.MethodPost, "/files/"+a+"/make-first", nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, resp.status)
	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{a, c, b}, petPhotoIDs(pet.Photos))

	// Следующая загрузка встаёт в конец (position = max+1).
	d := addPetPhoto(t, tokens.AccessToken, petID)
	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{a, c, b, d}, petPhotoIDs(pet.Photos))

	// Удаление основной делает основной следующую.
	del := doRequest(t, http.MethodDelete, "/files/"+a, nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, del.status)
	pet = getPetPhotos(t, tokens.AccessToken, petID)
	require.Equal(t, []string{c, b, d}, petPhotoIDs(pet.Photos))
}

func TestFilesMakeFirst_UnconfirmedAndMissing404(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	// Неподтверждённая строка (complete не вызван).
	pending := requestPetPhotoUploadURL(t, tokens.AccessToken, petID, "image/jpeg")
	resp := doRequest(t, http.MethodPost, "/files/"+pending.FileID+"/make-first", nil, tokens.AccessToken)
	require.Equal(t, http.StatusNotFound, resp.status)

	// Несуществующий file_id.
	resp = doRequest(t, http.MethodPost, "/files/"+uuidOther()+"/make-first", nil, tokens.AccessToken)
	require.Equal(t, http.StatusNotFound, resp.status)
}

func TestFilesMakeFirst_ForeignPet404(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Іван")
	stranger := newAccessUser(t, "Петро")
	petID := createPet(t, owner.token, "Барсик")
	fileID := addPetPhoto(t, owner.token, petID)

	resp := doRequest(t, http.MethodPost, "/files/"+fileID+"/make-first", nil, stranger.token)
	require.Equal(t, http.StatusNotFound, resp.status)
}

func TestFilesMakeFirst_ViewRole403_FullRoleAllowed(t *testing.T) {
	resetDB(t)
	owner := newAccessUser(t, "Іван")
	viewer := newAccessUser(t, "Петро")
	full := newAccessUser(t, "Ольга")
	petID := createPet(t, owner.token, "Барсик")
	a := addPetPhoto(t, owner.token, petID)
	b := addPetPhoto(t, owner.token, petID)
	grantAccess(t, owner, viewer, petID, "view")
	grantAccess(t, owner, full, petID, "full")

	// view видит фотографии, но менять порядок не может.
	pet := getPetPhotos(t, viewer.token, petID)
	require.Equal(t, []string{a, b}, petPhotoIDs(pet.Photos))
	resp := doRequest(t, http.MethodPost, "/files/"+b+"/make-first", nil, viewer.token)
	require.Equal(t, http.StatusForbidden, resp.status)
	pet = getPetPhotos(t, owner.token, petID)
	require.Equal(t, []string{a, b}, petPhotoIDs(pet.Photos))

	// full — может.
	resp = doRequest(t, http.MethodPost, "/files/"+b+"/make-first", nil, full.token)
	require.Equalf(t, http.StatusNoContent, resp.status, "%s", resp.body)
	pet = getPetPhotos(t, owner.token, petID)
	require.Equal(t, []string{b, a}, petPhotoIDs(pet.Photos))
}

// Операция «сделать первым» недоступна для owner_type без поддержки — 400.
func TestFilesMakeFirst_EventFile400(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")
	eventID := createEventReturningID(t, tokens.AccessToken, petID, "2024-01-01T10:00:00Z", "weight", map[string]any{"amount": 4.2})

	upload := requestEventFileUploadURL(t, tokens.AccessToken, eventID, "image/jpeg", nil)
	complete := doRequest(t, http.MethodPost, "/files/"+upload.FileID+"/complete", nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, complete.status)

	resp := doRequest(t, http.MethodPost, "/files/"+upload.FileID+"/make-first", nil, tokens.AccessToken)
	require.Equal(t, http.StatusBadRequest, resp.status)
}

func TestFilesUploadUrl_UnknownOwnerType(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	resp := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type":   "event_photo",
		"owner_id":     petID,
		"content_type": "image/jpeg",
	}, tokens.AccessToken)
	require.Equal(t, http.StatusBadRequest, resp.status)
}

func TestFilesUploadUrl_BadContentType(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	resp := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type":   "pet_photo",
		"owner_id":     petID,
		"content_type": "application/pdf",
	}, tokens.AccessToken)
	require.Equal(t, http.StatusBadRequest, resp.status)
}

func TestFilesUploadUrl_ForeignPetOwnership404(t *testing.T) {
	resetDB(t)
	ownerTokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, ownerTokens.AccessToken, "Іван")
	petID := createPet(t, ownerTokens.AccessToken, "Барсик")

	strangerTokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, strangerTokens.AccessToken, "Петро")

	resp := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type":   "pet_photo",
		"owner_id":     petID,
		"content_type": "image/jpeg",
	}, strangerTokens.AccessToken)
	require.Equal(t, http.StatusNotFound, resp.status)
}

func TestFilesUploadUrl_DeletedPet404(t *testing.T) {
	resetDB(t)
	tokens := registerUser(t, uniqueLogin(t), "password123")
	createProfile(t, tokens.AccessToken, "Іван")
	petID := createPet(t, tokens.AccessToken, "Барсик")

	deleteResp := doRequest(t, http.MethodDelete, "/pet/"+petID, nil, tokens.AccessToken)
	require.Equal(t, http.StatusNoContent, deleteResp.status)

	resp := doRequest(t, http.MethodPost, "/files/upload-url", map[string]any{
		"owner_type":   "pet_photo",
		"owner_id":     petID,
		"content_type": "image/jpeg",
	}, tokens.AccessToken)
	require.Equal(t, http.StatusNotFound, resp.status)
}
