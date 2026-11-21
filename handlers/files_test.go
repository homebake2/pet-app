package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"myauthservice/models"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	fakePresignedPutURL = "https://fake-s3.example.com/put"
	fakePresignedGetURL = "https://fake-s3.example.com/get"
)

// fakeStorage — тестовая реализация Storage без сетевых обращений: presign
// возвращает фиксированные URL, DeleteObject только запоминает ключ.
type fakeStorage struct {
	deletedKeys []string
	deleteErr   error
}

func (f *fakeStorage) PresignPutURL(ctx context.Context, objectKey, contentType string) (string, int, error) {
	return fakePresignedPutURL, 300, nil
}

func (f *fakeStorage) PresignGetURL(ctx context.Context, objectKey string) (string, error) {
	return fakePresignedGetURL, nil
}

func (f *fakeStorage) DeleteObject(ctx context.Context, objectKey string) error {
	f.deletedKeys = append(f.deletedKeys, objectKey)
	return f.deleteErr
}

// setupFakeStorage подменяет пакетную переменную storage на fakeStorage на
// время теста — аналогично setupMockDB для database.DB.
func setupFakeStorage(t *testing.T) *fakeStorage {
	t.Helper()
	fs := &fakeStorage{}
	original := storage
	storage = fs
	t.Cleanup(func() { storage = original })
	return fs
}

func filesRequest(t *testing.T, method, path string, body any, authed bool) *http.Request {
	t.Helper()
	r := doRequest(method, path, body)
	if authed {
		r.Header.Set("Authorization", "Bearer "+validAccessToken(t, testUserID))
	}
	return r
}

func expectPetOwnership(mock sqlmock.Sqlmock, petID string, userID string, count int) {
	query := mock.ExpectQuery(`SELECT CASE WHEN p\.user_id = \$2 THEN 'owner' ELSE pa\.role END\s+FROM pet p\s+LEFT JOIN pet_access pa`).
		WithArgs(petID, userID)
	if count == 0 {
		query.WillReturnError(sql.ErrNoRows)
		return
	}
	query.WillReturnRows(sqlmock.NewRows([]string{"role"}).AddRow("owner"))
}

// --- POST /files/upload-url ---

func TestFilesUploadUrlHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	mock.ExpectExec(`INSERT INTO file \(id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at\)`).
		WillReturnResult(sqlmock.NewResult(0, 1))

	body := models.PostFilesUploadUrlRequest{OwnerType: "pet_photo", OwnerID: testPetID, ContentType: "image/jpeg"}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	require.Equal(t, http.StatusOK, w.Code)
	var resp models.PostFilesUploadUrlResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.NotEmpty(t, resp.FileID)
	assert.Equal(t, fakePresignedPutURL, resp.UploadURL)
	assert.Equal(t, "image/jpeg", resp.ContentType)
	assert.Equal(t, 300, resp.ExpiresIn)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_Unauthorized(t *testing.T) {
	w := httptest.NewRecorder()
	body := models.PostFilesUploadUrlRequest{OwnerType: "pet_photo", OwnerID: testPetID, ContentType: "image/jpeg"}
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, false))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestFilesUploadUrlHandler_UnknownOwnerType(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)

	body := models.PostFilesUploadUrlRequest{OwnerType: "event_photo", OwnerID: testPetID, ContentType: "image/jpeg"}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_OwnershipFailure(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnership(mock, testPetID, testUserID, 0)

	body := models.PostFilesUploadUrlRequest{OwnerType: "pet_photo", OwnerID: testPetID, ContentType: "image/jpeg"}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_BadContentType(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectPetOwnership(mock, testPetID, testUserID, 1)

	body := models.PostFilesUploadUrlRequest{OwnerType: "pet_photo", OwnerID: testPetID, ContentType: "application/pdf"}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_MissingFields(t *testing.T) {
	w := httptest.NewRecorder()
	body := models.PostFilesUploadUrlRequest{OwnerType: "", OwnerID: "", ContentType: ""}
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, false))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// --- POST /files/{file_id}/complete ---

var fileRowColumns = []string{
	"id", "owner_type", "owner_id", "user_id", "object_key", "content_type", "filename", "position", "confirmed_at", "created_at",
}

const testFileID = "66666666-6666-6666-6666-666666666666"

func expectGetFileByID(mock sqlmock.Sqlmock, fileID, ownerID, userID, objectKey string, confirmedAt any) {
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WithArgs(fileID).
		WillReturnRows(sqlmock.NewRows(fileRowColumns).AddRow(
			fileID, "pet_photo", ownerID, userID, objectKey, "image/jpeg", nil, nil, confirmedAt, time.Now(),
		))
}

func TestFilesCompleteHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)

	// Без placement действует replace_main; фотографий нет — новая становится первой.
	expectPetPhotoReplace(mock, "", "")

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// expectPetPhotoReplace мокирует транзакцию ConfirmFileReplaceFirst: при
// непустом firstID текущая первая строка (с firstKey) удаляется, новая
// получает position = 0.
func expectPetPhotoReplace(mock sqlmock.Sqlmock, firstID, firstKey string) {
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	rows := sqlmock.NewRows([]string{"id", "object_key"})
	if firstID != "" {
		rows.AddRow(firstID, firstKey)
	}
	mock.ExpectQuery(`SELECT id, object_key FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL AND id != \$3\s+ORDER BY position ASC, created_at ASC\s+LIMIT 1`).
		WillReturnRows(rows)
	if firstID != "" {
		mock.ExpectExec(`DELETE FROM file WHERE id = \$1`).
			WithArgs(firstID).
			WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = 0 WHERE id = \$1`).
		WithArgs(testFileID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if firstID != "" {
		mock.ExpectQuery(`SELECT k FROM \(SELECT DISTINCT unnest\(\$1::text\[\]\) AS k\) keys\s+WHERE NOT EXISTS`).
			WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(firstKey))
	}
	mock.ExpectCommit()
}

// replace_main при существующих фотографиях: первая удаляется (строка и
// объект S3), остальные не трогаются, 409 не бывает.
func TestFilesCompleteHandler_PetPhoto_ReplaceMainDeletesFirst(t *testing.T) {
	mock := setupMockDB(t)
	fs := setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	oldID := "77777777-7777-7777-7777-777777777777"
	oldKey := "pet_photo/" + testPetID + "/" + oldID
	expectPetPhotoReplace(mock, oldID, oldKey)

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete?placement=replace_main", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Contains(t, fs.deletedKeys, oldKey)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Если на объект первой фотографии указывает другая строка file, объект S3
// сохраняется.
func TestFilesCompleteHandler_PetPhoto_ReplaceMainKeepsReferencedObject(t *testing.T) {
	mock := setupMockDB(t)
	fs := setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	oldID := "77777777-7777-7777-7777-777777777777"
	oldKey := "pet_photo/" + testPetID + "/" + oldID

	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT id, object_key FROM file`).
		WillReturnRows(sqlmock.NewRows([]string{"id", "object_key"}).AddRow(oldID, oldKey))
	mock.ExpectExec(`DELETE FROM file WHERE id = \$1`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = 0 WHERE id = \$1`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT k FROM`).WillReturnRows(sqlmock.NewRows([]string{"k"}))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, fs.deletedKeys)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesCompleteHandler_PetPhoto_UnknownPlacement400(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete?placement=bogus", nil, true), testFileID)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Для остальных owner_type placement игнорируется (даже неизвестное значение).
func TestFilesCompleteHandler_EventFile_PlacementIgnored(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "event_file/" + testEventID + "/" + testFileID
	expectGetEventFileByID(mock, testFileID, testEventID, testUserID, objectKey)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT\(\*\), MAX\(position\) FROM file`).
		WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(0, nil))
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = \$1 WHERE id = \$2`).
		WithArgs(int32(0), testFileID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete?placement=bogus", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// expectPetPhotoConfirm мокирует транзакцию ConfirmFileUpToN для pet_photo:
// count подтверждённых строк и их максимальный position; при newPosition != nil
// ожидается UPDATE с этим position и commit, иначе (лимит) — rollback.
func expectPetPhotoConfirm(mock sqlmock.Sqlmock, count int, maxPosition any, newPosition any) {
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT\(\*\), MAX\(position\) FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(count, maxPosition))
	if newPosition == nil {
		mock.ExpectRollback()
		return
	}
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = \$1 WHERE id = \$2`).
		WithArgs(newPosition, testFileID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
}

// Новая фотография питомца подтверждается в конец порядка: position = max+1.
func TestFilesCompleteHandler_PetPhoto_AppendedToEnd(t *testing.T) {
	mock := setupMockDB(t)
	setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	expectPetPhotoConfirm(mock, 4, 7, int32(8))

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete?placement=append", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// При пяти подтверждённых фотографиях шестая даёт 409 и не подтверждается.
func TestFilesCompleteHandler_PetPhoto_LimitReached409(t *testing.T) {
	mock := setupMockDB(t)
	setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	expectPetPhotoConfirm(mock, 5, 4, nil)

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete?placement=append", nil, true), testFileID)

	assert.Equal(t, http.StatusConflict, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- POST /files/{file_id}/make-first ---

func expectMakeFirstOrder(mock sqlmock.Sqlmock, ids ...string) {
	rows := sqlmock.NewRows([]string{"id"})
	for _, id := range ids {
		rows.AddRow(id)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT id FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL\s+ORDER BY position ASC`).
		WillReturnRows(rows)
}

func TestFilesMakeFirstHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, time.Now())
	expectPetOwnership(mock, testPetID, testUserID, 1)
	expectMakeFirstOrder(mock, "77777777-7777-7777-7777-777777777777", testFileID)
	mock.ExpectExec(`UPDATE file SET position = ordered\.new_position`).
		WithArgs("pet_photo", testPetID, testFileID).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesByIDHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true))

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Уже первая фотография: перестановки нет, ответ успешный (идемпотентность).
func TestFilesMakeFirstHandler_AlreadyFirstIsNoop(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, time.Now())
	expectPetOwnership(mock, testPetID, testUserID, 1)
	expectMakeFirstOrder(mock, testFileID, "77777777-7777-7777-7777-777777777777")
	mock.ExpectRollback()

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesMakeFirstHandler_UnsupportedOwnerType400(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "event_file/" + testEventID + "/" + testFileID
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WithArgs(testFileID).
		WillReturnRows(sqlmock.NewRows(fileRowColumns).AddRow(
			testFileID, "event_file", testEventID, testUserID, objectKey, "application/pdf", nil, 0, time.Now(), time.Now(),
		))
	expectEventFileOwnership(mock, testEventID, testUserID, 1)

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesMakeFirstHandler_ViewRole403(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, time.Now())
	expectPetRole(mock, "view")

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusForbidden, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesMakeFirstHandler_FileNotFound404(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WillReturnError(sql.ErrNoRows)

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Неподтверждённая строка для операции не существует.
func TestFilesMakeFirstHandler_UnconfirmedFile404(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	expectPetOwnership(mock, testPetID, testUserID, 1)

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesMakeFirstHandler_OwnershipRecheckFails404(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, time.Now())
	expectPetOwnership(mock, testPetID, testUserID, 0)

	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/make-first", nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesMakeFirstHandler_InvalidFileID(t *testing.T) {
	w := httptest.NewRecorder()
	FilesMakeFirstHandler(w, filesRequest(t, http.MethodPost, "/files/not-a-uuid/make-first", nil, true), "not-a-uuid")
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestFilesCompleteHandler_OwnershipRecheckFails(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, nil)
	// Питомец мог быть удалён/передан между upload-url и complete — та же
	// проверка владения, повторно выполненная и не пройденная.
	expectPetOwnership(mock, testPetID, testUserID, 0)

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesCompleteHandler_FileNotFound(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WillReturnError(sql.ErrNoRows)

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesCompleteHandler_InvalidFileID(t *testing.T) {
	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/not-a-uuid/complete", nil, true), "not-a-uuid")
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// --- DELETE /files/{file_id} ---

func TestFilesDeleteHandler_Success(t *testing.T) {
	mock := setupMockDB(t)
	fs := setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	now := time.Now()
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, now)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	mock.ExpectBegin()
	mock.ExpectQuery(`DELETE FROM file WHERE id = \$1 RETURNING object_key`).
		WithArgs(testFileID).
		WillReturnRows(sqlmock.NewRows([]string{"object_key"}).AddRow(objectKey))
	mock.ExpectQuery(`SELECT k FROM \(SELECT DISTINCT unnest\(\$1::text\[\]\) AS k\) keys\s+WHERE NOT EXISTS`).
		WillReturnRows(sqlmock.NewRows([]string{"k"}).AddRow(objectKey))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/"+testFileID, nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Contains(t, fs.deletedKeys, objectKey)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Ссылочные строки file (файлы настроек напоминания, ставшие файлами факта)
// делят один object_key: пока на объект указывает другая строка, объект S3
// не удаляется — удаление файла не ломает файлы остальных владельцев.
func TestFilesDeleteHandler_ObjectKeptWhileReferenced(t *testing.T) {
	mock := setupMockDB(t)
	fs := setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	now := time.Now()
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, now)
	expectPetOwnership(mock, testPetID, testUserID, 1)
	mock.ExpectBegin()
	mock.ExpectQuery(`DELETE FROM file WHERE id = \$1 RETURNING object_key`).
		WithArgs(testFileID).
		WillReturnRows(sqlmock.NewRows([]string{"object_key"}).AddRow(objectKey))
	mock.ExpectQuery(`SELECT k FROM \(SELECT DISTINCT unnest\(\$1::text\[\]\) AS k\) keys\s+WHERE NOT EXISTS`).
		WillReturnRows(sqlmock.NewRows([]string{"k"}))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/"+testFileID, nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.NotContains(t, fs.deletedKeys, objectKey)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesDeleteHandler_NotFound(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WillReturnError(sql.ErrNoRows)

	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/"+testFileID, nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestFilesDeleteHandler_RepeatIsIdempotent411404 — повторный вызов на уже
// удалённый file_id трактуется клиентом как «уже удалено» (та же идиома,
// что и повторный DELETE /pet/{id}), см. «Удаление файла».
func TestFilesDeleteHandler_RepeatReturns404(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WillReturnError(sql.ErrNoRows)

	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/"+testFileID, nil, true), testFileID)
	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesDeleteHandler_OwnershipRecheckFails(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "pet_photo/" + testPetID + "/" + testFileID
	now := time.Now()
	expectGetFileByID(mock, testFileID, testPetID, testUserID, objectKey, now)
	expectPetOwnership(mock, testPetID, testUserID, 0)

	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/"+testFileID, nil, true), testFileID)

	assert.Equal(t, http.StatusNotFound, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesDeleteHandler_InvalidFileID(t *testing.T) {
	w := httptest.NewRecorder()
	FilesDeleteHandler(w, filesRequest(t, http.MethodDelete, "/files/not-a-uuid", nil, true), "not-a-uuid")
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// --- routing ---

func TestFilesByIDHandler_RoutesComplete(t *testing.T) {
	w := httptest.NewRecorder()
	FilesByIDHandler(w, filesRequest(t, http.MethodPost, "/files/not-a-uuid/complete", nil, true))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestFilesByIDHandler_RoutesDelete(t *testing.T) {
	w := httptest.NewRecorder()
	FilesByIDHandler(w, filesRequest(t, http.MethodDelete, "/files/not-a-uuid", nil, true))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestFilesByIDHandler_CompleteWrongMethod(t *testing.T) {
	w := httptest.NewRecorder()
	FilesByIDHandler(w, filesRequest(t, http.MethodGet, "/files/"+testFileID+"/complete", nil, true))
	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

func TestFilesByIDHandler_DeleteWrongMethod(t *testing.T) {
	w := httptest.NewRecorder()
	FilesByIDHandler(w, filesRequest(t, http.MethodGet, "/files/"+testFileID, nil, true))
	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

// --- event_file (кардинальность «до N») ---

const testEventID = "88888888-8888-8888-8888-888888888888"

func expectEventFileOwnership(mock sqlmock.Sqlmock, eventID string, userID string, count int) {
	query := mock.ExpectQuery(eventForUserQuery).WithArgs(eventID, userID)
	if count == 0 {
		query.WillReturnError(sql.ErrNoRows)
		return
	}
	query.WillReturnRows(eventRow(eventID, "weight", `{"amount":5}`, time.Now().Add(-time.Hour)))
	expectEventPets(mock, eventID, petRex)
	expectWritable(mock, true)
}

func TestFilesUploadUrlHandler_EventFile_Success(t *testing.T) {
	mock := setupMockDB(t)
	setupFakeStorage(t)
	expectTokensValid(mock, testUserID)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)
	mock.ExpectExec(`INSERT INTO file \(id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at\)`).
		WillReturnResult(sqlmock.NewResult(0, 1))

	filename := "analysis.pdf"
	body := models.PostFilesUploadUrlRequest{OwnerType: "event_file", OwnerID: testEventID, ContentType: "application/pdf", Filename: &filename}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_EventFile_FilenameTooLong(t *testing.T) {
	mock := setupMockDB(t)

	filename := strings.Repeat("a", 256)
	body := models.PostFilesUploadUrlRequest{OwnerType: "event_file", OwnerID: testEventID, ContentType: "application/pdf", Filename: &filename}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesUploadUrlHandler_EventFile_BadContentType(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)

	body := models.PostFilesUploadUrlRequest{OwnerType: "event_file", OwnerID: testEventID, ContentType: "video/mp4"}
	w := httptest.NewRecorder()
	FilesUploadUrlHandler(w, filesRequest(t, http.MethodPost, "/files/upload-url", body, true))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectGetEventFileByID(mock sqlmock.Sqlmock, fileID, eventID, userID, objectKey string) {
	mock.ExpectQuery(`SELECT id, owner_type, owner_id, user_id, object_key, content_type, filename, position, confirmed_at, created_at\s+FROM file\s+WHERE id = \$1`).
		WithArgs(fileID).
		WillReturnRows(sqlmock.NewRows(fileRowColumns).AddRow(
			fileID, "event_file", eventID, userID, objectKey, "application/pdf", nil, nil, nil, time.Now(),
		))
}

func TestFilesCompleteHandler_UpToN_FirstFile_PositionZero(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "event_file/" + testEventID + "/" + testFileID
	expectGetEventFileByID(mock, testFileID, testEventID, testUserID, objectKey)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)

	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT\(\*\), MAX\(position\) FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(0, nil))
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = \$1 WHERE id = \$2`).
		WithArgs(int32(0), testFileID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesCompleteHandler_UpToN_NextPosition(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "event_file/" + testEventID + "/" + testFileID
	expectGetEventFileByID(mock, testFileID, testEventID, testUserID, objectKey)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)

	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT\(\*\), MAX\(position\) FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(3, 2))
	mock.ExpectExec(`UPDATE file SET confirmed_at = now\(\), position = \$1 WHERE id = \$2`).
		WithArgs(int32(3), testFileID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusNoContent, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFilesCompleteHandler_UpToN_LimitReached409(t *testing.T) {
	mock := setupMockDB(t)
	expectTokensValid(mock, testUserID)
	objectKey := "event_file/" + testEventID + "/" + testFileID
	expectGetEventFileByID(mock, testFileID, testEventID, testUserID, objectKey)
	expectEventFileOwnership(mock, testEventID, testUserID, 1)

	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock\(hashtextextended\(\$1, 0\)\)`).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT COUNT\(\*\), MAX\(position\) FROM file\s+WHERE owner_type = \$1 AND owner_id = \$2 AND confirmed_at IS NOT NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"count", "max"}).AddRow(10, 9))
	mock.ExpectRollback()

	w := httptest.NewRecorder()
	FilesCompleteHandler(w, filesRequest(t, http.MethodPost, "/files/"+testFileID+"/complete", nil, true), testFileID)

	assert.Equal(t, http.StatusConflict, w.Code)
	require.NoError(t, mock.ExpectationsWereMet())
}
