package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// petPhotoOwnerType — owner_type, под которым фотография питомца
// зарегистрирована в реестре типов владельцев generic-механизма файлов
// сущностей (см. handlers/files.go, «Фотография питомца — Backend»).
const petPhotoOwnerType = "pet_photo"

// petPhotoMaxCount — лимит кардинальности «до N» для pet_photo (см.
// «Фотография питомца — Backend»).
const petPhotoMaxCount = 5

// attachPetPhoto заполняет photos (по position ASC, не более
// petPhotoMaxCount) и photo_url (url первой) детального ответа питомца по
// подтверждённым строкам file (см. «Фотография питомца — Backend», раздел
// «Чтение»). Если фотографий нет — photos пустой массив, photo_url nil.
// Отдельная проверка владения не нужна: она уже выполнена при выборке самого
// питомца.
func attachPetPhoto(w http.ResponseWriter, r *http.Request, petID uuid.UUID, pet *models.PetIdResponse) bool {
	files, err := database.GetFilesForOwner(petPhotoOwnerType, petID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения фотографий питомца")
		return false
	}
	if len(files) > petPhotoMaxCount {
		files = files[:petPhotoMaxCount]
	}

	pet.Photos = make([]models.PetPhoto, 0, len(files))
	if len(files) == 0 {
		return true
	}

	if storage == nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Хранилище файлов не сконфигурировано")
		return false
	}

	for _, file := range files {
		url, err := storage.PresignGetURL(r.Context(), file.ObjectKey)
		if err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на фотографию")
			return false
		}
		pet.Photos = append(pet.Photos, models.PetPhoto{FileID: file.ID.String(), URL: url})
	}

	firstURL := pet.Photos[0].URL
	pet.PhotoURL = &firstURL
	firstFileID := pet.Photos[0].FileID
	pet.PhotoFileID = &firstFileID
	return true
}

// attachPetPhotos — батч-версия attachPetPhoto для GET /pet: один запрос к
// file под все id питомцев списка вместо N+1 (presign-запросы к S3 не
// требуют сети, поэтому цикл по каждому найденному файлу не создаёт лишних
// обращений к БД).
func attachPetPhotos(w http.ResponseWriter, r *http.Request, petIDs []uuid.UUID, items []models.PetItem) bool {
	files, err := database.GetFirstConfirmedFilesForOwners(petPhotoOwnerType, petIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения фотографий питомцев")
		return false
	}
	if len(files) == 0 {
		return true
	}
	if storage == nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Хранилище файлов не сконфигурировано")
		return false
	}

	for i := range items {
		id, err := uuid.Parse(items[i].ID)
		if err != nil {
			continue
		}
		file, found := files[id]
		if !found {
			continue
		}
		url, err := storage.PresignGetURL(r.Context(), file.ObjectKey)
		if err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось подписать ссылку на фотографию")
			return false
		}
		items[i].PhotoURL = &url
	}
	return true
}

// isValidBirthDate проверяет, что дата рождения питомца в формате "YYYY-MM-DD".
func isValidBirthDate(birthDate string) bool {
	_, err := time.Parse("2006-01-02", birthDate)
	return err == nil
}

// isBirthDateNotTooOld проверяет, что дата рождения питомца не раньше, чем
// 500 лет назад от текущей даты сервера. Вызывается только для уже
// прошедшего проверку формата значения birthDate.
func isBirthDateNotTooOld(birthDate string) bool {
	t, err := time.Parse("2006-01-02", birthDate)
	if err != nil {
		return false
	}
	return !t.Before(time.Now().AddDate(-500, 0, 0))
}

// createPetWeightEvent best-effort создаёт событие типа weight для питомца
// с value={amount: weight} и date_time = текущее время сервера. Ошибка
// только логируется, не проваливая запрос клиента (POST /pet и
// PUT /pet/{id} не должны откатываться/падать из-за этого побочного
// эффекта — см. «Вес питомца — Backend», а также bestEffortDeleteObject в
// handlers/files.go как аналогичный пример в этой кодовой базе).
func createPetWeightEvent(userID string, petID uuid.UUID, weight float64) {
	fields := models.EventFields{
		Date:  time.Now().UTC().Format(time.RFC3339Nano),
		Type:  "weight",
		Value: json.RawMessage(fmt.Sprintf(`{"amount":%s}`, strconv.FormatFloat(weight, 'f', -1, 64))),
	}
	if _, err := database.InsertEvent(userID, []uuid.UUID{petID}, fields, ""); err != nil {
		log.Printf("failed to create weight event for pet %s: %v", petID, err)
	}
}

// PetHandler обрабатывает /pet (без id): список и создание.
func PetHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		GetAllPetHandler(w, r)
	case http.MethodPost:
		CreatePetHandler(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// PetByIDHandler обрабатывает /pet/{id} (получение, изменение, удаление)
// /pet/{id}/events (получение событий питомца) и
// /pet/{id}/reminders/upcoming (ближайшие напоминания питомца).
func PetByIDHandler(w http.ResponseWriter, r *http.Request) {
	segments := pathSegments(r, "/pet/")

	if len(segments) == 2 && segments[1] == "events" {
		petID, err := uuid.Parse(segments[0])
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
			return
		}
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		GetPetEventsHandler(w, r, petID)
		return
	}

	// Доступ к питомцу: /pet/{id}/access-invites[/{invite_id}] и
	// /pet/{id}/access[/{user_id}|/me] (см. handlers/pet_access.go).
	if len(segments) >= 2 && (segments[1] == "access" || segments[1] == "access-invites") {
		PetAccessHandler(w, r, segments)
		return
	}

	if len(segments) == 2 && segments[1] == "transfer" {
		petID, err := uuid.Parse(segments[0])
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный id питомца")
			return
		}
		PetTransferHandler(w, r, petID)
		return
	}

	if len(segments) == 3 && segments[1] == "reminders" && segments[2] == "upcoming" {
		petID, err := uuid.Parse(segments[0])
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
			return
		}
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		GetPetUpcomingRemindersHandler(w, r, petID)
		return
	}

	if len(segments) == 3 && segments[1] == "vetpassport" && segments[2] == "files" {
		petID, err := uuid.Parse(segments[0])
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
			return
		}
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		GetVetpassportFilesHandler(w, r, petID)
		return
	}

	// Ветпаспорт: /pet/{id}/vaccinations|diseases|vet-visits|allergies|medications
	// (см. handlers/vetpassport.go) — те же GET (список)/POST (создание), что
	// и /pet/{id}/events, но для 5 новых pet_id-scoped сущностей.
	if len(segments) == 2 {
		if handler, known := petChildResourceHandlers[segments[1]]; known {
			petID, err := uuid.Parse(segments[0])
			if err != nil {
				writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
				return
			}
			switch r.Method {
			case http.MethodGet:
				handler.list(w, r, petID)
			case http.MethodPost:
				handler.create(w, r, petID)
			default:
				writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			}
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		GetPetHandler(w, r)
	case http.MethodPut:
		UpdatePetHandler(w, r)
	case http.MethodDelete:
		DeletePetHandler(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// CreatePetHandler обрабатывает POST /pet
func CreatePetHandler(w http.ResponseWriter, r *http.Request) {
	var req models.CreatePetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}

	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Species) == "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поля name и species обязательны")
		return
	}

	if len(req.Name) > models.PetNameMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле name превышает допустимую длину")
		return
	}

	if req.Notes != nil && len(*req.Notes) > models.PetNotesMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле notes превышает допустимую длину")
		return
	}

	if req.Breed != nil && len(*req.Breed) > models.PetBreedMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле breed превышает допустимую длину")
		return
	}

	if msg := models.ValidateBreedCustom(req.Breed, req.BreedCustom); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	if req.Color != nil && len(*req.Color) > models.PetColorMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле color превышает допустимую длину")
		return
	}

	if req.Gender != nil && !models.IsValidGender(*req.Gender) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение gender")
		return
	}

	if req.Habitation != nil && !models.IsValidHabitation(*req.Habitation) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение habitation")
		return
	}

	if req.BirthDate != nil && !isValidBirthDate(*req.BirthDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат birth_date, ожидается YYYY-MM-DD")
		return
	}

	if req.BirthDate != nil && !isBirthDateNotTooOld(*req.BirthDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле birth_date не может быть раньше, чем 500 лет назад")
		return
	}

	if req.Weight != nil && !isValidWeight(*req.Weight) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле weight должно быть в диапазоне 0.001–400")
		return
	}

	if req.MicrochipNumber != nil && len(*req.MicrochipNumber) > models.PetMicrochipNumberMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле microchip_number превышает допустимую длину")
		return
	}

	if req.RingNumber != nil && len(*req.RingNumber) > models.PetRingNumberMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле ring_number превышает допустимую длину")
		return
	}

	if req.WaterType != nil && !models.IsValidWaterType(*req.WaterType) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение water_type")
		return
	}

	if req.EnclosureVolumeL != nil && !isValidEnclosureVolumeL(*req.EnclosureVolumeL) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле enclosure_volume_l должно быть в диапазоне 0.1–5000")
		return
	}

	if req.GroupSize != nil && !isValidGroupSize(*req.GroupSize) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле group_size должно быть целым числом в диапазоне 1–10000")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	if idempotencyKey != "" {
		reserved, err := database.ReservePetIdempotencyKey(userID, idempotencyKey)
		if err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
			return
		}
		if !reserved {
			existingPetID, hasPetID, err := database.GetPetIDByIdempotencyKey(userID, idempotencyKey)
			if err != nil {
				writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
				return
			}
			if hasPetID {
				pet, err := database.GetPetForUser(existingPetID, userID)
				if err != nil {
					writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения питомца")
					return
				}
				writeJSON(w, http.StatusCreated, pet)
				return
			}
			// pet_id IS NULL: редкая гонка параллельных запросов с одним
			// ключом — fail open, продолжаем как обычное создание (см.
			// «Добавление питомца — Backend»).
		}
	}

	newPetID, err := database.InsertPet(userID, req)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось создать питомца")
		return
	}

	if req.Weight != nil {
		createPetWeightEvent(userID, newPetID, *req.Weight)
	}

	if idempotencyKey != "" {
		if err := database.FinalizePetIdempotencyKey(userID, idempotencyKey, newPetID); err != nil {
			writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Питомец создан, но не удалось завершить idempotency key")
			return
		}
	}

	pet, err := database.GetPetForUser(newPetID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Питомец создан, но не удалось получить его данные")
		return
	}

	writeJSON(w, http.StatusCreated, pet)
}

// GetAllPetHandler обрабатывает GET /pet
func GetAllPetHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	pets, err := database.GetAccessiblePetsByUserID(userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось получить питомцев")
		return
	}

	notices, err := database.ListPetAccessNotices(userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось получить уведомления о доступе")
		return
	}

	// Владельцы питомцев загружаются одним запросом на весь список.
	ownerIDs := make([]string, 0, len(pets))
	seenOwners := make(map[string]bool, len(pets))
	for _, pet := range pets {
		if !seenOwners[pet.OwnerID] {
			seenOwners[pet.OwnerID] = true
			ownerIDs = append(ownerIDs, pet.OwnerID)
		}
	}
	ownerNames, err := database.GetOwnerNames(ownerIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось получить владельцев питомцев")
		return
	}

	response := models.PetResponse{
		Items:      make([]models.PetItem, 0, len(pets)),
		AccessLost: make([]models.PetAccessLostItem, 0, len(notices)),
	}
	petIDs := make([]uuid.UUID, 0, len(pets))

	for _, pet := range pets {
		var breedCustom *string
		if pet.BreedCustom.Valid {
			breedCustom = &pet.BreedCustom.String
		}
		response.Items = append(response.Items, models.PetItem{
			ID:          pet.ID.String(),
			Name:        pet.Name,
			Breed:       pet.Breed.String,
			BreedCustom: breedCustom,
			Species:     pet.Species,
			Access:      pet.Access,
			Owner:       models.PetOwnerRef{ID: pet.OwnerID, Name: ownerNames[pet.OwnerID]},
		})
		petIDs = append(petIDs, pet.ID)
	}
	for _, notice := range notices {
		response.AccessLost = append(response.AccessLost, models.PetAccessLostItem{
			PetID:      notice.PetID.String(),
			Name:       notice.Name,
			Species:    notice.Species,
			Reason:     notice.Reason,
			OccurredAt: notice.OccurredAt.UTC().Format(time.RFC3339),
		})
	}

	if !attachPetPhotos(w, r, petIDs, response.Items) {
		return
	}

	if err := attachPetTasks(userID, petIDs, response.Items); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Не удалось получить напоминания питомцев")
		return
	}

	writeJSON(w, http.StatusOK, response)
}

// attachPetTasks дописывает питомцам списка их дела одним запросом на весь
// список. petIDs и items идут в одном порядке.
func attachPetTasks(userID string, petIDs []uuid.UUID, items []models.PetItem) error {
	now := time.Now().UTC()
	tasks, err := database.GetPetTasks(userID, petIDs, now, now.Add(models.PetListTaskHorizon))
	if err != nil {
		return err
	}
	for i, petID := range petIDs {
		task, found := tasks[petID]
		if !found {
			continue
		}
		items[i].Task = &models.PetListTask{
			ReminderID: task.ReminderID.String(),
			Type:       task.Type,
			Value:      task.Value,
			RemindAt:   task.RemindAt.UTC().Format(time.RFC3339),
		}
		if task.SourceTitle.Valid {
			title := task.SourceTitle.String
			items[i].Task.SourceTitle = &title
		}
	}
	return nil
}

// GetPetHandler обрабатывает GET /pet/{id}
func GetPetHandler(w http.ResponseWriter, r *http.Request) {
	petID, err := parsePetIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	pet, ok := resolveAccessiblePet(w, petID, userID, petNeedRead)
	if !ok {
		return
	}

	if !attachPetPhoto(w, r, petID, pet) {
		return
	}

	writeJSON(w, http.StatusOK, pet)
}

func UpdatePetHandler(w http.ResponseWriter, r *http.Request) {
	petID, err := parsePetIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// Профиль питомца изменяют владелец и участник с полным доступом; участник
	// с ролью view получает 403.
	pet, ok := resolveAccessiblePet(w, petID, userID, petNeedWrite)
	if !ok {
		return
	}

	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный JSON")
		return
	}

	var req models.UpdatePetRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный JSON")
		return
	}

	if err := req.ApplyExplicitNullClears(bodyBytes); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный JSON")
		return
	}

	// Удаление питомца (is_deleted) — операция владельца, независимо от роли
	// участника.
	if req.IsDeleted != nil && pet.Access != database.PetRoleOwner {
		writeForbidden(w)
		return
	}

	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле name не может быть пустым")
		return
	}

	if req.Name != nil && len(*req.Name) > models.PetNameMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле name превышает допустимую длину")
		return
	}

	if req.Notes != nil && len(*req.Notes) > models.PetNotesMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле notes превышает допустимую длину")
		return
	}

	if req.Breed != nil && len(*req.Breed) > models.PetBreedMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле breed превышает допустимую длину")
		return
	}

	// Итоговая порода — переданная в запросе либо текущая; собственное название
	// допустимо только при итоговом breed = other.
	effectiveBreed := pet.Breed
	if req.Breed != nil {
		effectiveBreed = req.Breed
	}
	if msg := models.ValidateBreedCustom(effectiveBreed, req.BreedCustom); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	if req.Color != nil && len(*req.Color) > models.PetColorMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле color превышает допустимую длину")
		return
	}

	if req.Species != nil && strings.TrimSpace(*req.Species) == "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле species не может быть пустым")
		return
	}

	if req.Gender != nil && !models.IsValidGender(*req.Gender) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение gender")
		return
	}

	if req.Habitation != nil && !models.IsValidHabitation(*req.Habitation) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение habitation")
		return
	}

	if req.BirthDate != nil && !isValidBirthDate(*req.BirthDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат birth_date, ожидается YYYY-MM-DD")
		return
	}

	if req.BirthDate != nil && !isBirthDateNotTooOld(*req.BirthDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле birth_date не может быть раньше, чем 500 лет назад")
		return
	}

	if req.Weight != nil && !isValidWeight(*req.Weight) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле weight должно быть в диапазоне 0.001–400")
		return
	}

	if req.MicrochipNumber != nil && len(*req.MicrochipNumber) > models.PetMicrochipNumberMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле microchip_number превышает допустимую длину")
		return
	}

	if req.RingNumber != nil && len(*req.RingNumber) > models.PetRingNumberMaxLen {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле ring_number превышает допустимую длину")
		return
	}

	if req.WaterType != nil && !models.IsValidWaterType(*req.WaterType) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректное значение water_type")
		return
	}

	if req.EnclosureVolumeL != nil && !isValidEnclosureVolumeL(*req.EnclosureVolumeL) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле enclosure_volume_l должно быть в диапазоне 0.1–5000")
		return
	}

	if req.GroupSize != nil && !isValidGroupSize(*req.GroupSize) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле group_size должно быть целым числом в диапазоне 1–10000")
		return
	}

	if err := database.UpdatePet(petID, req); err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка обновления питомца")
		return
	}

	if req.Weight != nil {
		createPetWeightEvent(userID, petID, *req.Weight)
	}

	w.WriteHeader(http.StatusNoContent)
}

// DeletePetHandler обрабатывает DELETE /pet/{id}
func DeletePetHandler(w http.ResponseWriter, r *http.Request) {
	petID, err := parsePetIDFromPath(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id питомца")
		return
	}

	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	// Удалить питомца может только владелец: участник с любой ролью получает 403.
	if _, ok := resolvePetRole(w, petID, userID, petNeedOwner); !ok {
		return
	}

	orphanKeys, err := database.DeletePet(petID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка удаления питомца")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	w.WriteHeader(http.StatusNoContent)
}
