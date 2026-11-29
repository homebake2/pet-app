package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Вакцинации — см. «Вакцинации — Backend». Одна запись — одна прививка:
// запланированная либо сделанная. Список, создание (в том числе массовое),
// редактирование, отметка «выполнено» и её отмена, удаление; следующая прививка
// — отдельная запланированная запись, связанная с предыдущей.

// vaccinationDefaultReminderTime — время напоминания на плановую дату по
// умолчанию.
const vaccinationDefaultReminderTime = models.VaccinationDefaultReminder

// vaccinationReminderTimeOfDay возвращает время суток напоминания на
// плановую дату 'HH:MM[:SS]' из запроса либо 09:00 по умолчанию.
func vaccinationReminderTimeOfDay(requested *string) string {
	if requested == nil || *requested == "" {
		return vaccinationDefaultReminderTime
	}
	return normalizeTimeOfDay(*requested)
}

// vaccinationEventValue строит value записей типа vaccination: {"name": name}
// у факта и основного напоминания, {"name": name, "vaccination_date":
// "YYYY-MM-DD"} у дополнительных напоминаний (vaccinationDate != nil). Сервер
// не формирует локализованных подписей: название типа подставляет клиент.
func vaccinationEventValue(name string, vaccinationDate *time.Time) (json.RawMessage, error) {
	value := struct {
		Name            string `json:"name"`
		VaccinationDate string `json:"vaccination_date,omitempty"`
	}{Name: name}
	if vaccinationDate != nil {
		value.VaccinationDate = vaccinationDate.Format("2006-01-02")
	}
	return json.Marshal(value)
}

// vaccinationFactFields строит дату факта вакцинации и проверяет правило
// факта. С временем суток — момент в поясе loc, не позднее текущего, has_time =
// true. Без времени — календарная дата как полночь UTC, не позднее текущей
// даты в поясе loc, has_time = false. Нарушение — reminderHTTPError с кодом
// 400 и сообщением message.
func vaccinationFactFields(date time.Time, timeOfDay sql.NullString, loc *time.Location, now time.Time, message string) (eventDate time.Time, hasTime bool, err error) {
	if timeOfDay.Valid {
		moment := localMoment(date, timeOfDay.String, loc)
		if msg := validateFactDate(moment); msg != "" {
			return time.Time{}, false, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, message)
		}
		return moment.UTC(), true, nil
	}
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	if date.After(today) {
		return time.Time{}, false, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, message)
	}
	return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC), false, nil
}

const vaccinationAdministeredInFutureMessage = "Дата введения вакцинации не может быть в будущем"

// createVaccinationFact создаёт факт type=vaccination со значением
// {"name": <название вакцины>} на дату введения прививки (с временем либо без
// него) — побочный эффект POST/PATCH /pet/{id}/vaccinations. Ошибка
// возвращается вызывающему: создание факта входит в основной контракт ответа
// (administered_event_id).
func createVaccinationFact(exec database.Executor, userID string, petID uuid.UUID, date time.Time, timeOfDay sql.NullString, loc *time.Location, name string, now time.Time) (uuid.UUID, error) {
	value, err := vaccinationEventValue(name, nil)
	if err != nil {
		return uuid.Nil, err
	}
	eventDate, hasTime, err := vaccinationFactFields(date, timeOfDay, loc, now, vaccinationAdministeredInFutureMessage)
	if err != nil {
		return uuid.Nil, err
	}
	return database.InsertEventWith(exec, userID, []uuid.UUID{petID}, models.EventFields{
		Date:     eventDateString(eventDate),
		Type:     "vaccination",
		Value:    value,
		DateOnly: !hasTime,
	}, "")
}

// vaccinationReminderMoment строит момент напоминания на дату (следующей
// вакцинации либо дополнительного) и проверяет, что он строго в будущем.
func vaccinationReminderMoment(date time.Time, timeOfDay string, loc *time.Location, now time.Time) (time.Time, error) {
	moment := localMoment(date, timeOfDay, loc)
	if !moment.After(now) {
		return time.Time{}, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Момент напоминания вакцинации должен быть в будущем")
	}
	return moment, nil
}

// createVaccinationReminderPlan создаёт настройки напоминания вакцинации:
// type=vaccination, разовое расписание на date, одно напоминание. source —
// vaccination (напоминание на следующую вакцинацию) либо vaccination_extra
// (дополнительное). vaccinationDate — дата следующей вакцинации для
// value.vaccination_date дополнительного напоминания (nil у основного);
// repeat — повтор основного напоминания. Возвращает id настроек.
func createVaccinationReminderPlan(exec database.Executor, source, userID string, petID, vaccinationID uuid.UUID, date time.Time, timeOfDay string, loc *time.Location, tz, name string, vaccinationDate *time.Time, repeat sql.NullInt64, now time.Time) (uuid.UUID, error) {
	value, err := vaccinationEventValue(name, vaccinationDate)
	if err != nil {
		return uuid.Nil, err
	}
	moment, err := vaccinationReminderMoment(date, timeOfDay, loc, now)
	if err != nil {
		return uuid.Nil, err
	}
	ownerID, err := uuid.Parse(userID)
	if err != nil {
		return uuid.Nil, err
	}
	planID := uuid.New()
	plan := models.ReminderPlanDB{
		ID:                 planID,
		UserID:             ownerID,
		Source:             source,
		SourceID:           uuid.NullUUID{UUID: vaccinationID, Valid: true},
		Type:               "vaccination",
		Value:              value,
		FrequencyType:      models.ReminderFrequencyOnce,
		Times:              []string{timeOfDay},
		StartDate:          date,
		TZ:                 tz,
		RepeatIntervalDays: repeat,
	}
	if err := database.InsertReminderPlanWith(exec, plan, []uuid.UUID{petID}, []models.ReminderMoment{{RemindAt: moment.UTC()}}); err != nil {
		return uuid.Nil, err
	}
	return planID, nil
}

// rescheduleVaccinationReminderPlan переносит существующие настройки
// напоминания вакцинации на новый момент (разовое расписание — как
// изменение расписания в «Напоминания — Backend», эндпоинт C): будущее
// незавершённое напоминание заменяется, закрытые и прошедшие не
// затрагиваются. Новый момент обязан быть строго в будущем. Возвращает ключи
// объектов S3 без ссылок.
func rescheduleVaccinationReminderPlan(exec database.Executor, plan models.ReminderPlanDB, date time.Time, timeOfDay string, loc *time.Location, tz string, now time.Time) ([]string, error) {
	if _, err := vaccinationReminderMoment(date, timeOfDay, loc, now); err != nil {
		return nil, err
	}
	spec := reminderScheduleSpec{
		FrequencyType: models.ReminderFrequencyOnce,
		Times:         []reminderTimeSlot{{Time: timeOfDay}},
		StartDate:     date,
	}
	closed, err := database.ListClosedRemindMomentsWith(exec, plan.ID)
	if err != nil {
		return nil, err
	}
	moments := computeReminderMoments(spec, loc, now, closed, models.ReminderMaxMomentsPerOperation)
	if len(moments) == 0 {
		return nil, newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, "Момент напоминания вакцинации должен быть в будущем")
	}
	orphanKeys, err := database.DeleteFutureOpenRemindersWith(exec, plan.ID, now)
	if err != nil {
		return nil, err
	}
	if _, err := database.InsertRemindersWith(exec, plan.ID, moments); err != nil {
		return nil, err
	}
	err = database.UpdateReminderPlanWith(exec, plan.ID, database.ReminderPlanUpdate{Schedule: planScheduleFromSpec(spec, tz)})
	return orphanKeys, err
}

// syncVaccinationFact приводит факт прививки на дату введения в соответствие
// с PATCH — см. «Вакцинации — Backend», раздел «Редактирование»: связь «одна
// прививка — один факт», поэтому существующий факт обновляется на месте, а не
// пересоздаётся.
//
//   - связанного факта нет (или он удалён, например, из календаря) и в
//     запросе переданы administered_date либо administered_time (в том числе
//     null) — создаётся новый;
//   - факт существует и в запросе изменилась дата (dateChanged), передано
//     время либо изменилось название (rename) — обновляются его дата, время
//     суток либо отсутствие времени (has_time) и value.name; время суток, не
//     переданное в этом запросе, берётся из сохранённого в прививке
//     administered_time (administeredTime — итоговое значение);
//   - иначе факт не трогается.
//
// Итоговый момент факта не может быть позднее текущего (правило факта).
//
// Возвращает новое значение ссылки на факт для UpdateVaccinationWith, либо
// nil, если ссылку менять не нужно.
func syncVaccinationFact(exec database.Executor, userID string, petID uuid.UUID, currentEventID uuid.NullUUID, date time.Time, dateChanged bool, administeredTime sql.NullString, timeProvided bool, rename bool, loc *time.Location, name string, now time.Time) (*uuid.NullUUID, error) {
	var existing *models.EventDB
	if currentEventID.Valid {
		event, err := database.GetEventByIDForUpdateWith(exec, currentEventID.UUID)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err == nil {
			existing = event
		}
	}

	if existing == nil {
		if !dateChanged && !timeProvided {
			return nil, nil
		}
		newEventID, err := createVaccinationFact(exec, userID, petID, date, administeredTime, loc, name, now)
		if err != nil {
			return nil, err
		}
		return &uuid.NullUUID{UUID: newEventID, Valid: true}, nil
	}

	if !dateChanged && !timeProvided && !rename {
		return nil, nil
	}

	eventDate, hasTime, err := vaccinationFactFields(date, administeredTime, loc, now, vaccinationAdministeredInFutureMessage)
	if err != nil {
		return nil, err
	}
	var value *json.RawMessage
	if rename {
		v, err := vaccinationEventValue(name, nil)
		if err != nil {
			return nil, err
		}
		value = &v
	}
	if err := database.UpdateEventWith(exec, existing.ID, &eventDate, nil, nil, value); err != nil {
		return nil, err
	}
	if err := database.UpdateEventHasTimeWith(exec, existing.ID, hasTime); err != nil {
		return nil, err
	}
	return nil, nil
}

// vaccinationMainReminder — результат синхронизации напоминания на плановую
// дату при PATCH.
type vaccinationMainReminder struct {
	// link — новое значение reminder_plan_id; nil — ссылку менять не нужно.
	link *uuid.NullUUID
	// exists — напоминание на плановую дату существует после операции;
	// timeOfDay — его время суток 'HH:MM'.
	exists     bool
	timeOfDay  string
	orphanKeys []string
}

// syncVaccinationMainReminder приводит настройки напоминания на плановую дату в
// соответствие с PATCH запланированной прививки:
//
//   - add_reminder=false — настройки жёстко удаляются;
//   - add_reminder=true, настроек нет — создаются новые (момент в будущем);
//   - переданы scheduled_date или reminder_time, а расписание настроек
//     отличается от итогового момента — расписание переносится на него.
//
// Изменение названия (rename) обновляет value.name существующих настроек.
// reminder_repeat задаёт повтор (repeat != nil); значение, отличное от none,
// допустимо только когда напоминание существует после операции.
func syncVaccinationMainReminder(exec database.Executor, userID string, vaccination *models.VaccinationDB, req models.UpdateVaccinationRequest, scheduled time.Time, repeat *sql.NullInt64, loc *time.Location, tz, name string, rename bool, now time.Time) (vaccinationMainReminder, error) {
	var existing *database.ReminderPlanFull
	if vaccination.ReminderPlanID.Valid {
		plan, lookupErr := database.GetReminderPlanForUserWith(exec, vaccination.ReminderPlanID.UUID, userID, true)
		if lookupErr != nil && lookupErr != sql.ErrNoRows {
			return vaccinationMainReminder{}, lookupErr
		}
		if lookupErr == nil {
			existing = plan
		}
	}

	finish := func(res vaccinationMainReminder, created bool) (vaccinationMainReminder, error) {
		if repeat == nil {
			return res, nil
		}
		if !res.exists {
			if repeat.Valid {
				return res, vaccinationBadRequest("Повтор напоминания допустим, только когда напоминание на плановую дату существует либо создаётся этим запросом")
			}
			return res, nil
		}
		if created {
			return res, nil
		}
		err := database.UpdateReminderPlanWith(exec, existing.ID, database.ReminderPlanUpdate{RepeatIntervalDays: repeat})
		return res, err
	}

	flag := req.AddReminder
	if flag != nil && !*flag {
		if existing == nil {
			return finish(vaccinationMainReminder{}, false)
		}
		keys, err := database.DeleteReminderPlanWith(exec, existing.ID)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		return finish(vaccinationMainReminder{link: &uuid.NullUUID{}, orphanKeys: keys}, false)
	}

	if existing == nil {
		if flag == nil {
			return finish(vaccinationMainReminder{}, false)
		}
		timeOfDay := vaccinationReminderTimeOfDay(req.ReminderTime)
		var days sql.NullInt64
		if repeat != nil {
			days = *repeat
		}
		planID, err := createVaccinationReminderPlan(exec, models.ReminderSourceVaccination, userID, vaccination.PetID, vaccination.ID, scheduled, timeOfDay, loc, tz, name, nil, days, now)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		return finish(vaccinationMainReminder{link: &uuid.NullUUID{UUID: planID, Valid: true}, exists: true, timeOfDay: timeOfDay}, true)
	}

	timeOfDay := extraPlanTimeOfDay(existing.ReminderPlanDB)
	if req.ReminderTime != nil && *req.ReminderTime != "" {
		timeOfDay = normalizeTimeOfDay(*req.ReminderTime)
	}
	res := vaccinationMainReminder{exists: true, timeOfDay: timeOfDay}

	if rename {
		value, err := vaccinationEventValue(name, nil)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		if err := database.UpdateReminderPlanWith(exec, existing.ID, database.ReminderPlanUpdate{Value: &value}); err != nil {
			return vaccinationMainReminder{}, err
		}
	}

	scheduleTouched := req.ScheduledDate != nil || (req.ReminderTime != nil && *req.ReminderTime != "")
	if scheduleTouched && !extraPlanMatches(existing.ReminderPlanDB, scheduled, timeOfDay) {
		keys, err := rescheduleVaccinationReminderPlan(exec, existing.ReminderPlanDB, scheduled, timeOfDay, loc, tz, now)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		res.orphanKeys = keys
	}
	return finish(res, false)
}

// closeVaccinationReminders жёстко удаляет настройки напоминания на плановую
// дату и все дополнительные напоминания прививки вместе с их напоминаниями.
// Возвращает ключи объектов S3 без ссылок.
func closeVaccinationReminders(tx *sql.Tx, vaccination *models.VaccinationDB) ([]string, error) {
	var orphanKeys []string
	if vaccination.ReminderPlanID.Valid {
		keys, err := database.DeleteReminderPlanWith(tx, vaccination.ReminderPlanID.UUID)
		if err != nil {
			return nil, err
		}
		orphanKeys = append(orphanKeys, keys...)
	}
	extraKeys, err := deleteVaccinationExtraRemindersWith(tx, vaccination.ID)
	if err != nil {
		return nil, err
	}
	return append(orphanKeys, extraKeys...), nil
}

// vaccinationResponseFromDB строит GetVaccinationResponse.
func vaccinationResponseFromDB(v models.VaccinationDB, extraReminders []models.VaccinationExtraReminderResponse, filesCount int) models.VaccinationResponse {
	if extraReminders == nil {
		extraReminders = []models.VaccinationExtraReminderResponse{}
	}
	text := func(s sql.NullString) *string {
		if !s.Valid {
			return nil
		}
		value := s.String
		return &value
	}
	date := func(t sql.NullTime) *string {
		if !t.Valid {
			return nil
		}
		value := t.Time.Format("2006-01-02")
		return &value
	}
	resp := models.VaccinationResponse{
		ID:                    v.ID.String(),
		PetID:                 v.PetID.String(),
		Name:                  v.Name,
		ScheduledDate:         date(v.ScheduledDate),
		AdministeredDate:      date(v.AdministeredDate),
		AdministeredTime:      text(v.AdministeredTime),
		ReminderRepeat:        models.VaccinationRepeatNone,
		PreviousVaccinationID: uuidStringPtr(v.PreviousVaccinationID),
		HasSuccessor:          v.HasSuccessor,
		BatchID:               uuidStringPtr(v.BatchID),
		Manufacturer:          text(v.Manufacturer),
		BatchNumber:           text(v.BatchNumber),
		BatchExpiresOn:        date(v.BatchExpiresOn),
		Clinic:                text(v.Clinic),
		Veterinarian:          text(v.Veterinarian),
		AdministeredEventID:   uuidStringPtr(v.AdministeredEventID),
		ExtraReminders:        extraReminders,
		FilesCount:            filesCount,
	}
	if v.ReminderPlanID.Valid {
		resp.ReminderPlanID = uuidStringPtr(v.ReminderPlanID)
		resp.ReminderTime = text(v.ReminderTime)
		resp.ReminderRepeat = models.VaccinationRepeatFromDays(v.ReminderRepeatDays)
	}
	return resp
}

func uuidStringPtr(id uuid.NullUUID) *string {
	if !id.Valid {
		return nil
	}
	s := id.UUID.String()
	return &s
}

// validateVaccinationDetails проверяет поля сведений о вакцине: длины и
// формат batch_expires_on.
func validateVaccinationDetails(d models.VaccinationDetails) string {
	limited := []struct {
		name  string
		value *string
		max   int
	}{
		{"manufacturer", d.Manufacturer, models.VaccinationDetailMaxLen},
		{"batch_number", d.BatchNumber, models.VaccinationBatchNumberMax},
		{"clinic", d.Clinic, models.VaccinationDetailMaxLen},
		{"veterinarian", d.Veterinarian, models.VaccinationDetailMaxLen},
	}
	for _, field := range limited {
		if field.value != nil && utf8.RuneCountInString(*field.value) > field.max {
			return "Поле " + field.name + " превышает допустимую длину"
		}
	}
	if d.BatchExpiresOn != nil && *d.BatchExpiresOn != "" && !isValidDateOnly(*d.BatchExpiresOn) {
		return "Некорректный формат batch_expires_on, ожидается YYYY-MM-DD"
	}
	return ""
}

func hasVaccinationDetails(d models.VaccinationDetails) bool {
	for _, value := range []*string{d.Manufacturer, d.BatchNumber, d.BatchExpiresOn, d.Clinic, d.Veterinarian} {
		if value != nil && *value != "" {
			return true
		}
	}
	return false
}

// validateVaccinationRepeat проверяет значение reminder_repeat.
func validateVaccinationRepeat(repeat *string) string {
	if repeat == nil {
		return ""
	}
	if _, ok := models.VaccinationRepeatDays(*repeat); !ok {
		return "Некорректное значение reminder_repeat"
	}
	return ""
}

// validateVaccinationReminders проверяет напоминания создаваемой
// запланированной прививки; hasPlanned — запрос такую запись создаёт.
func validateVaccinationReminders(r models.VaccinationReminders, hasPlanned bool) string {
	if r.ReminderTime != nil && *r.ReminderTime != "" && !isValidTimeOfDay(*r.ReminderTime) {
		return "Некорректный формат reminder_time, ожидается HH:MM[:SS]"
	}
	if msg := validateVaccinationRepeat(r.ReminderRepeat); msg != "" {
		return msg
	}
	add := r.AddReminder != nil && *r.AddReminder
	repeats := r.ReminderRepeat != nil && *r.ReminderRepeat != "" && *r.ReminderRepeat != models.VaccinationRepeatNone
	if !hasPlanned && (add || repeats || len(r.ExtraReminders) > 0) {
		return "Напоминания задаются только у запланированной прививки"
	}
	if repeats && !add {
		return "Повтор напоминания допустим, только когда напоминание на плановую дату создаётся этим запросом"
	}
	return validateVaccinationExtraReminderItems(r.ExtraReminders, false)
}

func validateCreateVaccinationRequest(req models.CreateVaccinationRequest) string {
	if strings.TrimSpace(req.Name) == "" {
		return "Поле name обязательно"
	}
	if utf8.RuneCountInString(req.Name) > models.VaccinationNameMaxLen {
		return "Поле name превышает допустимую длину"
	}
	administered := req.AdministeredDate != nil && *req.AdministeredDate != ""
	scheduled := req.ScheduledDate != nil && *req.ScheduledDate != ""
	if administered == scheduled {
		return "Должна быть задана ровно одна из дат: administered_date или scheduled_date"
	}
	if administered && !isValidDateOnly(*req.AdministeredDate) {
		return "Некорректный формат administered_date, ожидается YYYY-MM-DD"
	}
	if scheduled && !isValidDateOnly(*req.ScheduledDate) {
		return "Некорректный формат scheduled_date, ожидается YYYY-MM-DD"
	}
	hasNext := req.NextDate != nil && *req.NextDate != ""
	if hasNext && !isValidDateOnly(*req.NextDate) {
		return "Некорректный формат next_date, ожидается YYYY-MM-DD"
	}
	hasTime := req.AdministeredTime != nil && *req.AdministeredTime != ""
	if hasTime && !isValidTimeOfDay(*req.AdministeredTime) {
		return "Некорректный формат administered_time, ожидается HH:MM[:SS]"
	}
	planned := req.PlannedID != nil && *req.PlannedID != ""
	if planned {
		if _, err := uuid.Parse(*req.PlannedID); err != nil {
			return "Поле planned_id должно быть UUID"
		}
	}
	if scheduled && (hasTime || hasNext || planned || hasVaccinationDetails(req.VaccinationDetails)) {
		return "У запланированной прививки не задаются время введения, сведения о вакцине, next_date и planned_id"
	}
	if msg := validateVaccinationDetails(req.VaccinationDetails); msg != "" {
		return msg
	}
	return validateVaccinationReminders(req.VaccinationReminders, scheduled || hasNext)
}

// GetPetVaccinationsHandler обрабатывает GET /pet/{id}/vaccinations.
func GetPetVaccinationsHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset, ok := parsePetEventsPaging(r)
	if !ok {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Параметры limit/offset должны быть неотрицательными целыми числами")
		return
	}
	if _, ok := resolvePetRole(w, petID, userID, petNeedRead); !ok {
		return
	}

	items, err := database.GetVaccinationsByPetID(petID, limit, offset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения прививок")
		return
	}

	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	filesCounts, err := database.CountFilesForOwners(vaccinationFileOwnerType, ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения количества файлов")
		return
	}

	extraPlans, err := database.ListVaccinationExtraPlansWith(database.DB, ids, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения дополнительных напоминаний прививок")
		return
	}
	extras := groupVaccinationExtraReminders(extraPlans)

	authors, err := vetPassportAuthors(userID, database.VaccinationTable, petID, ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения авторов прививок")
		return
	}

	resp := models.VaccinationListResponse{Items: make([]models.VaccinationResponse, 0, len(items))}
	for _, it := range items {
		item := vaccinationResponseFromDB(it, extras[it.ID], filesCounts[it.ID])
		item.Author = authors[it.ID]
		resp.Items = append(resp.Items, item)
	}
	writeJSON(w, http.StatusOK, resp)
}

// createPlannedReminders создаёт напоминания запланированной прививки: на
// плановую дату (если просят) и дополнительные. Возвращает ссылку на настройки
// напоминания на плановую дату и записывает её в строку прививки.
func createPlannedReminders(tx *sql.Tx, p vaccinationContext, petID, vaccinationID uuid.UUID, name string, scheduled time.Time, r models.VaccinationReminders) (uuid.NullUUID, error) {
	add := r.AddReminder != nil && *r.AddReminder
	timeOfDay := vaccinationReminderTimeOfDay(r.ReminderTime)
	var mainMoment *time.Time
	if add {
		moment := localMoment(scheduled, timeOfDay, p.loc)
		mainMoment = &moment
	}
	extras := make([]vaccinationExtraMoment, 0, len(r.ExtraReminders))
	for _, item := range r.ExtraReminders {
		date, _ := parseDateOnly(item.Date)
		extras = append(extras, vaccinationExtraMoment{date: date, moment: localMoment(date, normalizeTimeOfDay(item.Time), p.loc), fresh: true})
	}
	if err := validateVaccinationExtraMoments(extras, scheduled, mainMoment, true, p.now); err != nil {
		return uuid.NullUUID{}, err
	}

	var link uuid.NullUUID
	if add {
		repeat, _ := models.VaccinationRepeatDays(derefString(r.ReminderRepeat))
		planID, err := createVaccinationReminderPlan(tx, models.ReminderSourceVaccination, p.userID, petID, vaccinationID, scheduled, timeOfDay, p.loc, p.tz, name, nil, repeat, p.now)
		if err != nil {
			return uuid.NullUUID{}, err
		}
		link = uuid.NullUUID{UUID: planID, Valid: true}
		if err := database.UpdateVaccinationWith(tx, vaccinationID, database.VaccinationUpdate{ReminderPlanID: &link}); err != nil {
			return uuid.NullUUID{}, err
		}
	}
	if err := createVaccinationExtraReminders(tx, p.userID, petID, vaccinationID, r.ExtraReminders, p.loc, p.tz, name, scheduled, p.now); err != nil {
		return uuid.NullUUID{}, err
	}
	return link, nil
}

// vaccinationContext — общие параметры операции записи.
type vaccinationContext struct {
	userID string
	loc    *time.Location
	tz     string
	now    time.Time
}

// createNextVaccination создаёт следующую запланированную прививку после
// previous: то же название, связь с предыдущей. Если следующая уже есть — 409.
func createNextVaccination(tx *sql.Tx, p vaccinationContext, petID, previousID uuid.UUID, name, nextDate string, r models.VaccinationReminders, batchID uuid.NullUUID) (*models.VaccinationNext, error) {
	successor, err := database.GetVaccinationSuccessorIDWith(tx, previousID)
	if err != nil {
		return nil, err
	}
	if successor != uuid.Nil {
		return nil, vaccinationConflict("Следующая прививка уже запланирована")
	}
	scheduled, _ := parseDateOnly(nextDate)
	id, err := database.InsertVaccinationWith(tx, database.VaccinationInsert{
		PetID:         petID,
		UserID:        p.userID,
		Name:          name,
		ScheduledDate: sql.NullTime{Time: scheduled, Valid: true},
		PreviousID:    uuid.NullUUID{UUID: previousID, Valid: true},
		BatchID:       batchID,
	})
	if err != nil {
		return nil, err
	}
	link, err := createPlannedReminders(tx, p, petID, id, name, scheduled, r)
	if err != nil {
		return nil, err
	}
	return &models.VaccinationNext{ID: id.String(), ReminderPlanID: uuidStringPtr(link)}, nil
}

// snapshotVaccinationReminders запоминает напоминания прививки перед тем, как
// отметка «выполнено» их удалит.
func snapshotVaccinationReminders(tx *sql.Tx, v *models.VaccinationDB) (string, error) {
	snapshot := models.VaccinationReminderSnapshot{}
	if v.ReminderPlanID.Valid && v.ReminderTime.Valid {
		snapshot.AddReminder = true
		snapshot.ReminderTime = v.ReminderTime.String
		snapshot.ReminderRepeat = models.VaccinationRepeatFromDays(v.ReminderRepeatDays)
	}
	plans, err := database.ListVaccinationExtraPlansWith(tx, []uuid.UUID{v.ID}, true)
	if err != nil {
		return "", err
	}
	for _, plan := range plans {
		snapshot.ExtraReminders = append(snapshot.ExtraReminders, models.VaccinationExtraReminderRequest{
			Date: plan.StartDate.Format("2006-01-02"),
			Time: extraPlanTimeOfDay(plan)[:5],
		})
	}
	if !snapshot.AddReminder && len(snapshot.ExtraReminders) == 0 {
		return "", nil
	}
	data, err := json.Marshal(snapshot)
	return string(data), err
}

// vaccinationPerformed — когда и чем сделана прививка.
type vaccinationPerformed struct {
	date          time.Time
	timeOfDay     sql.NullString
	details       models.VaccinationDetails
	completionKey string
}

// completeVaccinationTx делает запланированную прививку сделанной: даты и
// сведения, факт в календаре, снятие напоминаний. Возвращает id факта и ключи
// объектов S3 без ссылок.
func completeVaccinationTx(tx *sql.Tx, p vaccinationContext, v *models.VaccinationDB, performed vaccinationPerformed) (uuid.UUID, []string, error) {
	if !v.IsPlanned() {
		return uuid.Nil, nil, vaccinationConflict("Прививка уже отмечена выполненной")
	}
	factID, err := createVaccinationFact(tx, p.userID, v.PetID, performed.date, performed.timeOfDay, p.loc, v.Name, p.now)
	if err != nil {
		return uuid.Nil, nil, err
	}
	snapshot, err := snapshotVaccinationReminders(tx, v)
	if err != nil {
		return uuid.Nil, nil, err
	}
	orphanKeys, err := closeVaccinationReminders(tx, v)
	if err != nil {
		return uuid.Nil, nil, err
	}
	upd := database.VaccinationUpdate{
		AdministeredDate:    &sql.NullTime{Time: performed.date, Valid: true},
		AdministeredTime:    &performed.timeOfDay,
		ReminderSnapshot:    &snapshot,
		AdministeredEventID: &uuid.NullUUID{UUID: factID, Valid: true},
		ReminderPlanID:      &uuid.NullUUID{},
	}
	if performed.completionKey != "" {
		upd.CompletionKey = &performed.completionKey
	}
	applyVaccinationDetails(&upd, performed.details)
	return factID, orphanKeys, database.UpdateVaccinationWith(tx, v.ID, upd)
}

// applyVaccinationDetails переносит переданные сведения в изменение строки;
// пустая строка очищает столбец.
func applyVaccinationDetails(upd *database.VaccinationUpdate, d models.VaccinationDetails) {
	if d.Manufacturer != nil {
		value := nullStringOf(d.Manufacturer)
		upd.Manufacturer = &value
	}
	if d.BatchNumber != nil {
		value := nullStringOf(d.BatchNumber)
		upd.BatchNumber = &value
	}
	if d.BatchExpiresOn != nil {
		value := nullDateOf(d.BatchExpiresOn)
		upd.BatchExpiresOn = &value
	}
	if d.Clinic != nil {
		value := nullStringOf(d.Clinic)
		upd.Clinic = &value
	}
	if d.Veterinarian != nil {
		value := nullStringOf(d.Veterinarian)
		upd.Veterinarian = &value
	}
}

// vaccinationCreateParams — входные данные создания прививки одного питомца.
type vaccinationCreateParams struct {
	vaccinationContext
	petID          uuid.UUID
	req            models.CreateVaccinationRequest
	batchID        uuid.NullUUID
	idempotencyKey string
}

// vaccinationCreateResult — результат создания прививки одного питомца.
type vaccinationCreateResult struct {
	id                  uuid.UUID
	administeredEventID uuid.NullUUID
	reminderPlanID      uuid.NullUUID
	next                *models.VaccinationNext
	orphanKeys          []string
}

func (r vaccinationCreateResult) links() models.VaccinationLinks {
	return models.VaccinationLinks{
		AdministeredEventID: uuidStringPtr(r.administeredEventID),
		ReminderPlanID:      uuidStringPtr(r.reminderPlanID),
		Next:                r.next,
	}
}

// createVaccinationTx создаёт прививку питомца в переданной транзакции:
// запланированную с напоминаниями, сделанную с фактом (и следующей по
// next_date) либо отмечает запланированную planned_id.
func createVaccinationTx(tx *sql.Tx, p vaccinationCreateParams) (vaccinationCreateResult, error) {
	var result vaccinationCreateResult
	req := p.req
	name := req.Name

	switch {
	case req.PlannedID != nil && *req.PlannedID != "":
		plannedID, _ := uuid.Parse(*req.PlannedID)
		planned, err := database.GetVaccinationByIDWith(tx, plannedID, true)
		if err != nil {
			return result, err
		}
		if planned.PetID != p.petID {
			return result, sql.ErrNoRows
		}
		date, _ := parseDateOnly(*req.AdministeredDate)
		factID, keys, err := completeVaccinationTx(tx, p.vaccinationContext, planned, vaccinationPerformed{
			date: date, timeOfDay: database.TimeOfDayHHMM(req.AdministeredTime), details: req.VaccinationDetails, completionKey: p.idempotencyKey,
		})
		if err != nil {
			return result, err
		}
		result.id, result.orphanKeys, name = plannedID, keys, planned.Name
		result.administeredEventID = uuid.NullUUID{UUID: factID, Valid: true}
	default:
		insert, err := database.VaccinationInsertFromRequest(p.petID, p.userID, req)
		if err != nil {
			return result, err
		}
		insert.IdempotencyKey = p.idempotencyKey
		if insert.AdministeredDate.Valid {
			factID, err := createVaccinationFact(tx, p.userID, p.petID, insert.AdministeredDate.Time, insert.AdministeredTime, p.loc, name, p.now)
			if err != nil {
				return result, err
			}
			result.administeredEventID = uuid.NullUUID{UUID: factID, Valid: true}
			insert.AdministeredEventID = result.administeredEventID
		} else {
			insert.BatchID = p.batchID
		}
		id, err := database.InsertVaccinationWith(tx, insert)
		if err != nil {
			return result, err
		}
		result.id = id
		if !insert.AdministeredDate.Valid {
			result.reminderPlanID, err = createPlannedReminders(tx, p.vaccinationContext, p.petID, id, name, insert.ScheduledDate.Time, req.VaccinationReminders)
			return result, err
		}
	}

	if req.NextDate != nil && *req.NextDate != "" {
		next, err := createNextVaccination(tx, p.vaccinationContext, p.petID, result.id, name, *req.NextDate, req.VaccinationReminders, p.batchID)
		if err != nil {
			return result, err
		}
		result.next = next
	}
	return result, nil
}

// replayVaccinationCreate отвечает на повтор запроса создания с тем же
// Idempotency-Key.
func replayVaccinationCreate(w http.ResponseWriter, petID uuid.UUID, key string) (handled bool) {
	if key == "" {
		return false
	}
	id, err := database.GetVaccinationIDByCreateKey(petID, key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
		return true
	}
	if id == uuid.Nil {
		return false
	}
	writeJSON(w, http.StatusCreated, models.IDResponse{ID: id.String()})
	return true
}

// CreateVaccinationHandler обрабатывает POST /pet/{id}/vaccinations.
func CreateVaccinationHandler(w http.ResponseWriter, r *http.Request, petID uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.CreateVaccinationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}

	if msg := validateCreateVaccinationRequest(req); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	if !resolvePetForVetPassportCreate(w, petID, userID) {
		return
	}
	// Повтор распознаётся до проверок моментов и состояния planned_id: запрос,
	// уже выполненный однажды, обязан вернуть id, а не 400 или 409.
	if replayVaccinationCreate(w, petID, idempotencyKey) {
		return
	}

	var result vaccinationCreateResult
	err := database.RunInTx(func(tx *sql.Tx) error {
		created, err := createVaccinationTx(tx, vaccinationCreateParams{
			vaccinationContext: vaccinationContext{userID: userID, loc: loc, tz: tz, now: time.Now().UTC()},
			petID:              petID, req: req, idempotencyKey: idempotencyKey,
		})
		result = created
		return err
	})
	if err != nil {
		if database.IsUniqueViolation(err) && replayVaccinationCreate(w, petID, idempotencyKey) {
			return
		}
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививку")
		return
	}
	deleteOrphanedObjects(r.Context(), result.orphanKeys)

	writeJSON(w, http.StatusCreated, models.VaccinationCreatedResponse{ID: result.id.String(), VaccinationLinks: result.links()})
}

// checkVaccinationPetsWritable проверяет доступ на запись по всему набору
// питомцев: недоступный, чужой либо мягко удалённый — 404 (приоритетнее),
// иначе роль view — 403.
func checkVaccinationPetsWritable(w http.ResponseWriter, userID string, petIDs []uuid.UUID) bool {
	accessible, err := database.GetAccessiblePetsWith(database.DB, userID, petIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения питомца")
		return false
	}
	for _, id := range petIDs {
		pet, found := accessible[id]
		if !found || pet.Deleted {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Питомец "+id.String()+" не найден")
			return false
		}
	}
	for _, id := range petIDs {
		if !database.CanWriteRole(accessible[id].Role) {
			writeForbidden(w)
			return false
		}
	}
	return true
}

// CreateVaccinationBulkHandler обрабатывает POST /vaccinations/bulk — одна и
// та же вакцинация для нескольких питомцев пользователя: самостоятельные
// записи, запрос атомарный.
func CreateVaccinationBulkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.CreateVaccinationBulkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if req.PlannedID != nil {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "При массовом создании planned_id задаётся в элементе pets")
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}
	if msg := validateCreateVaccinationRequest(req.CreateVaccinationRequest); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}

	if len(req.Pets) == 0 || len(req.Pets) > models.VaccinationBulkMaxPets {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pets должно содержать от 1 до 10 питомцев")
		return
	}
	petIDs := make([]uuid.UUID, 0, len(req.Pets))
	petRequests := make(map[uuid.UUID]models.CreateVaccinationRequest, len(req.Pets))
	for _, entry := range req.Pets {
		id, err := uuid.Parse(entry.PetID)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_id должно быть UUID")
			return
		}
		if _, seen := petRequests[id]; seen {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pets не должно содержать повторов питомца")
			return
		}
		petRequest := req.CreateVaccinationRequest
		petRequest.PlannedID = entry.PlannedID
		if msg := validateCreateVaccinationRequest(petRequest); msg != "" {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
			return
		}
		petRequests[id] = petRequest
		petIDs = append(petIDs, id)
	}

	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	if !checkVaccinationPetsWritable(w, userID, petIDs) {
		return
	}

	// Повтор с тем же Idempotency-Key: для питомцев, у которых запись уже
	// есть, возвращается её id.
	lookupExisting := func() (map[uuid.UUID]uuid.UUID, error) {
		existing := make(map[uuid.UUID]uuid.UUID, len(petIDs))
		if idempotencyKey == "" {
			return existing, nil
		}
		for _, id := range petIDs {
			existingID, err := database.GetVaccinationIDByCreateKey(id, idempotencyKey)
			if err != nil {
				return nil, err
			}
			if existingID != uuid.Nil {
				existing[id] = existingID
			}
		}
		return existing, nil
	}
	existing, err := lookupExisting()
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
		return
	}
	response := func(created map[uuid.UUID]vaccinationCreateResult) models.VaccinationBulkResponse {
		items := make([]models.VaccinationBulkItemResponse, 0, len(petIDs))
		for _, id := range petIDs {
			if result, ok := created[id]; ok {
				items = append(items, models.VaccinationBulkItemResponse{PetID: id.String(), ID: result.id.String(), VaccinationLinks: result.links()})
				continue
			}
			items = append(items, models.VaccinationBulkItemResponse{PetID: id.String(), ID: existing[id].String()})
		}
		return models.VaccinationBulkResponse{Items: items}
	}
	if len(existing) == len(petIDs) {
		writeJSON(w, http.StatusCreated, response(nil))
		return
	}

	// Запланированные записи (сами или следующие), созданные вместе, помнят это.
	var batchID uuid.NullUUID
	createsPlanned := (req.ScheduledDate != nil && *req.ScheduledDate != "") || (req.NextDate != nil && *req.NextDate != "")
	if createsPlanned && len(petIDs) > 1 {
		batchID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	}

	ctx := vaccinationContext{userID: userID, loc: loc, tz: tz, now: time.Now().UTC()}
	var created map[uuid.UUID]vaccinationCreateResult
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		created = make(map[uuid.UUID]vaccinationCreateResult, len(petIDs))
		orphanKeys = nil
		for _, id := range petIDs {
			if _, done := existing[id]; done {
				continue
			}
			result, err := createVaccinationTx(tx, vaccinationCreateParams{
				vaccinationContext: ctx, petID: id, req: petRequests[id], batchID: batchID, idempotencyKey: idempotencyKey,
			})
			if err != nil {
				return err
			}
			created[id] = result
			orphanKeys = append(orphanKeys, result.orphanKeys...)
		}
		return nil
	})
	if err != nil {
		if idempotencyKey != "" && database.IsUniqueViolation(err) {
			// Гонка параллельных запросов с одним ключом: записи уже созданы
			// конкурентным запросом.
			if raced, lookupErr := lookupExisting(); lookupErr == nil && len(raced) == len(petIDs) {
				existing = raced
				writeJSON(w, http.StatusCreated, response(nil))
				return
			}
		}
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививки")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusCreated, response(created))
}

// VaccinationByIDHandler обрабатывает /vaccinations/{id}: GET/PATCH/DELETE и
// POST /vaccinations/{id}/uncomplete.
func VaccinationByIDHandler(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDFromPath(r, "/vaccinations/")
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id прививки")
		return
	}
	segments := pathSegments(r, "/vaccinations/")
	if len(segments) == 2 && segments[1] == "uncomplete" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		UncompleteVaccinationHandler(w, r, id)
		return
	}
	if len(segments) != 1 {
		writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		GetVaccinationHandler(w, r, id)
	case http.MethodPatch:
		UpdateVaccinationHandler(w, r, id)
	case http.MethodDelete:
		DeleteVaccinationHandler(w, r, id)
	default:
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
	}
}

// vaccinationPatchFields приводит явные JSON null nullable-полей PATCH к
// пустой строке (соглашение «очистить»): encoding/json не отличает null от
// отсутствующего поля для *string.
func vaccinationPatchFields(body []byte, req *models.UpdateVaccinationRequest) {
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(body, &rawFields); err != nil {
		return
	}
	empty := ""
	isNull := func(name string) bool {
		raw, present := rawFields[name]
		return present && string(raw) == "null"
	}
	targets := []struct {
		name  string
		field **string
	}{
		{"administered_time", &req.AdministeredTime},
		{"manufacturer", &req.Manufacturer},
		{"batch_number", &req.BatchNumber},
		{"batch_expires_on", &req.BatchExpiresOn},
		{"clinic", &req.Clinic},
		{"veterinarian", &req.Veterinarian},
	}
	for _, target := range targets {
		if isNull(target.name) {
			value := empty
			*target.field = &value
		}
	}
}

// validateUpdateVaccinationRequest проверяет формат полей PATCH.
func validateUpdateVaccinationRequest(req models.UpdateVaccinationRequest) string {
	if req.Name != nil && (strings.TrimSpace(*req.Name) == "" || utf8.RuneCountInString(*req.Name) > models.VaccinationNameMaxLen) {
		return "Некорректное значение name"
	}
	dates := []struct {
		name  string
		value *string
	}{{"scheduled_date", req.ScheduledDate}, {"administered_date", req.AdministeredDate}, {"next_date", req.NextDate}}
	for _, date := range dates {
		if date.value != nil && !isValidDateOnly(*date.value) {
			return "Некорректный формат " + date.name + ", ожидается YYYY-MM-DD"
		}
	}
	if req.AdministeredTime != nil && *req.AdministeredTime != "" && !isValidTimeOfDay(*req.AdministeredTime) {
		return "Некорректный формат administered_time, ожидается HH:MM[:SS]"
	}
	if req.ReminderTime != nil && *req.ReminderTime != "" && !isValidTimeOfDay(*req.ReminderTime) {
		return "Некорректный формат reminder_time, ожидается HH:MM[:SS]"
	}
	if msg := validateVaccinationRepeat(req.ReminderRepeat); msg != "" {
		return msg
	}
	if msg := validateVaccinationDetails(req.VaccinationDetails); msg != "" {
		return msg
	}
	if req.ExtraReminders != nil {
		if msg := validateVaccinationExtraReminderItems(*req.ExtraReminders, true); msg != "" {
			return msg
		}
	}
	return ""
}

// validateUpdateVaccinationState проверяет, что поля PATCH соответствуют
// состоянию записи.
func validateUpdateVaccinationState(req models.UpdateVaccinationRequest, planned bool) string {
	d := req.VaccinationDetails
	hasDoneFields := req.AdministeredDate != nil || req.AdministeredTime != nil || req.NextDate != nil ||
		d.Manufacturer != nil || d.BatchNumber != nil || d.BatchExpiresOn != nil || d.Clinic != nil || d.Veterinarian != nil
	if planned {
		if hasDoneFields {
			return "Эти поля есть только у сделанной прививки"
		}
		return ""
	}
	if req.ScheduledDate != nil || req.ShiftExtraReminders != nil {
		return "Плановая дата меняется только у запланированной прививки"
	}
	hasReminderFields := req.AddReminder != nil || req.ReminderTime != nil || req.ReminderRepeat != nil || req.ExtraReminders != nil
	if hasReminderFields && req.NextDate == nil {
		return "Напоминания задаются только вместе с next_date"
	}
	return ""
}

func nullStringOf(s *string) sql.NullString {
	if s == nil || *s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

func nullDateOf(s *string) sql.NullTime {
	if s == nil || *s == "" {
		return sql.NullTime{}
	}
	t, _ := parseDateOnly(*s)
	return sql.NullTime{Time: t, Valid: true}
}

// UpdateVaccinationHandler обрабатывает PATCH /vaccinations/{id}.
func UpdateVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	vaccination, err := database.GetVaccinationByIDForUpdate(id)
	if err != nil {
		if err == sql.ErrNoRows {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Прививка не найдена")
			return
		}
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения прививки")
		return
	}

	if !resolvePetChildAccess(w, vaccination.PetID, userID, petNeedWrite, "Прививка не найдена") {
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	var req models.UpdateVaccinationRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	vaccinationPatchFields(body, &req)

	if msg := validateUpdateVaccinationRequest(req); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	shift := req.ShiftExtraReminders != nil && *req.ShiftExtraReminders
	if shift && (req.ScheduledDate == nil || req.ExtraReminders != nil) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "shift_extra_reminders допустим только вместе со сменой scheduled_date и без extra_reminders")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	ctx := vaccinationContext{userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}

	var links models.VaccinationLinks
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetVaccinationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if msg := validateUpdateVaccinationState(req, locked.IsPlanned()); msg != "" {
			return vaccinationBadRequest(msg)
		}
		if locked.IsPlanned() {
			links, orphanKeys, err = updatePlannedVaccination(tx, ctx, locked, req, shift)
			return err
		}
		links, err = updateDoneVaccination(tx, ctx, locked, req)
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось обновить прививку")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusOK, links)
}

// updatePlannedVaccination меняет запланированную прививку и приводит в
// соответствие её напоминания.
func updatePlannedVaccination(tx *sql.Tx, ctx vaccinationContext, locked *models.VaccinationDB, req models.UpdateVaccinationRequest, shift bool) (models.VaccinationLinks, []string, error) {
	var links models.VaccinationLinks
	name := locked.Name
	if req.Name != nil {
		name = *req.Name
	}
	rename := req.Name != nil

	scheduled := locked.ScheduledDate.Time
	if req.ScheduledDate != nil {
		scheduled, _ = parseDateOnly(*req.ScheduledDate)
	}
	changed := !scheduled.Equal(locked.ScheduledDate.Time)
	if shift && !changed {
		return links, nil, vaccinationBadRequest("shift_extra_reminders допустим только вместе со сменой scheduled_date на другое значение")
	}

	var repeat *sql.NullInt64
	if req.ReminderRepeat != nil {
		days, _ := models.VaccinationRepeatDays(*req.ReminderRepeat)
		repeat = &days
	}

	// Дополнительные напоминания читаются до изменения основного.
	existingExtras, err := database.ListVaccinationExtraPlansWith(tx, []uuid.UUID{locked.ID}, true)
	if err != nil {
		return links, nil, err
	}
	main, err := syncVaccinationMainReminder(tx, ctx.userID, locked, req, scheduled, repeat, ctx.loc, ctx.tz, name, rename, ctx.now)
	if err != nil {
		return links, nil, err
	}
	extraKeys, err := syncVaccinationExtraReminders(tx, vaccinationExtraSyncInput{
		userID: ctx.userID, vaccination: locked, req: req, existing: existingExtras,
		scheduled: scheduled, oldScheduled: locked.ScheduledDate.Time, changed: changed, shift: shift,
		hasMain: main.exists, mainTime: main.timeOfDay, rename: rename, name: name,
		loc: ctx.loc, tz: ctx.tz, now: ctx.now,
	})
	if err != nil {
		return links, nil, err
	}

	upd := database.VaccinationUpdate{Name: req.Name, ReminderPlanID: main.link}
	if req.ScheduledDate != nil {
		upd.ScheduledDate = &scheduled
	}
	if err := database.UpdateVaccinationWith(tx, locked.ID, upd); err != nil {
		return links, nil, err
	}

	current := locked.ReminderPlanID
	if main.link != nil {
		current = *main.link
	}
	links.ReminderPlanID = uuidStringPtr(current)
	return links, append(main.orphanKeys, extraKeys...), nil
}

// updateDoneVaccination меняет сделанную прививку: факт, сведения и, при
// next_date, следующую запланированную.
func updateDoneVaccination(tx *sql.Tx, ctx vaccinationContext, locked *models.VaccinationDB, req models.UpdateVaccinationRequest) (models.VaccinationLinks, error) {
	var links models.VaccinationLinks
	name := locked.Name
	if req.Name != nil {
		name = *req.Name
	}
	date := locked.AdministeredDate.Time
	if req.AdministeredDate != nil {
		date, _ = parseDateOnly(*req.AdministeredDate)
	}

	// Итоговое время суток введения: переданное значение (в том числе null —
	// время не указано) либо хранимое в прививке.
	timeOfDay := locked.AdministeredTime
	timeProvided := req.AdministeredTime != nil
	var timeUpdate *sql.NullString
	if timeProvided {
		timeOfDay = database.TimeOfDayHHMM(req.AdministeredTime)
		if timeOfDay != locked.AdministeredTime {
			timeUpdate = &timeOfDay
		}
	}

	factLink, err := syncVaccinationFact(tx, ctx.userID, locked.PetID, locked.AdministeredEventID, date, req.AdministeredDate != nil, timeOfDay, timeProvided, req.Name != nil, ctx.loc, name, ctx.now)
	if err != nil {
		return links, err
	}

	upd := database.VaccinationUpdate{Name: req.Name, AdministeredTime: timeUpdate, AdministeredEventID: factLink}
	if req.AdministeredDate != nil {
		upd.AdministeredDate = &sql.NullTime{Time: date, Valid: true}
	}
	applyVaccinationDetails(&upd, req.VaccinationDetails)
	if err := database.UpdateVaccinationWith(tx, locked.ID, upd); err != nil {
		return links, err
	}

	if req.NextDate != nil {
		reminders := models.VaccinationReminders{AddReminder: req.AddReminder, ReminderTime: req.ReminderTime, ReminderRepeat: req.ReminderRepeat}
		if req.ExtraReminders != nil {
			reminders.ExtraReminders = *req.ExtraReminders
		}
		if msg := validateVaccinationReminders(reminders, true); msg != "" {
			return links, vaccinationBadRequest(msg)
		}
		links.Next, err = createNextVaccination(tx, ctx, locked.PetID, locked.ID, name, *req.NextDate, reminders, uuid.NullUUID{})
		if err != nil {
			return links, err
		}
	}

	current := locked.AdministeredEventID
	if factLink != nil {
		current = *factLink
	}
	links.AdministeredEventID = uuidStringPtr(current)
	return links, nil
}

// CompleteVaccinationsHandler обрабатывает POST /vaccinations/complete —
// отметку «выполнено» одной или нескольких запланированных прививок (не более
// одной на питомца).
func CompleteVaccinationsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	var req models.CompleteVaccinationsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > models.VaccinationBulkMaxPets {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле ids должно содержать от 1 до 10 прививок")
		return
	}
	ids := make([]uuid.UUID, 0, len(req.IDs))
	seen := make(map[uuid.UUID]bool, len(req.IDs))
	for _, raw := range req.IDs {
		id, err := uuid.Parse(raw)
		if err != nil || seen[id] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле ids должно содержать различные UUID")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if req.PerformedDate == "" || !isValidDateOnly(req.PerformedDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_date, ожидается YYYY-MM-DD")
		return
	}
	if req.PerformedTime != nil && *req.PerformedTime != "" && !isValidTimeOfDay(*req.PerformedTime) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_time, ожидается HH:MM[:SS]")
		return
	}
	hasNext := req.NextDate != nil && *req.NextDate != ""
	if hasNext && !isValidDateOnly(*req.NextDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат next_date, ожидается YYYY-MM-DD")
		return
	}
	if msg := validateVaccinationDetails(req.VaccinationDetails); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	if msg := validateVaccinationReminders(req.VaccinationReminders, hasNext); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}

	petIDs := make([]uuid.UUID, 0, len(ids))
	seenPets := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		vaccination, err := database.GetVaccinationByIDForUpdate(id)
		if err != nil {
			writeVetPassportTxError(w, err, "Прививка не найдена", "Ошибка получения прививки")
			return
		}
		if seenPets[vaccination.PetID] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Одной отметкой нельзя отметить две прививки одного питомца")
			return
		}
		seenPets[vaccination.PetID] = true
		petIDs = append(petIDs, vaccination.PetID)
	}
	if !checkVaccinationPetsWritable(w, userID, petIDs) {
		return
	}

	date, _ := parseDateOnly(req.PerformedDate)
	performed := vaccinationPerformed{date: date, timeOfDay: database.TimeOfDayHHMM(req.PerformedTime), details: req.VaccinationDetails}
	ctx := vaccinationContext{userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}
	var batchID uuid.NullUUID
	if hasNext && len(ids) > 1 {
		batchID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	}

	// Строки блокируются в порядке id: две отметки с пересекающимися наборами
	// не зайдут во взаимную блокировку.
	lockOrder := append([]uuid.UUID(nil), ids...)
	sort.Slice(lockOrder, func(i, j int) bool { return lockOrder[i].String() < lockOrder[j].String() })

	var items map[uuid.UUID]models.CompleteVaccinationItem
	var orphanKeys []string
	err := database.RunInTx(func(tx *sql.Tx) error {
		items = make(map[uuid.UUID]models.CompleteVaccinationItem, len(ids))
		orphanKeys = nil
		for _, id := range lockOrder {
			locked, err := database.GetVaccinationByIDWith(tx, id, true)
			if err != nil {
				return err
			}
			factID, keys, err := completeVaccinationTx(tx, ctx, locked, performed)
			if err != nil {
				return err
			}
			orphanKeys = append(orphanKeys, keys...)
			item := models.CompleteVaccinationItem{ID: id.String(), AdministeredEventID: factID.String()}
			if hasNext {
				item.Next, err = createNextVaccination(tx, ctx, locked.PetID, id, locked.Name, *req.NextDate, req.VaccinationReminders, batchID)
				if err != nil {
					return err
				}
			}
			items[id] = item
		}
		return nil
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось отметить вакцинацию выполненной")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	resp := models.CompleteVaccinationsResponse{Items: make([]models.CompleteVaccinationItem, 0, len(ids))}
	for _, id := range ids {
		resp.Items = append(resp.Items, items[id])
	}
	writeJSON(w, http.StatusOK, resp)
}

// restoreVaccinationReminders воссоздаёт напоминания из снимка отметки: только
// те, чей момент всё ещё в будущем.
func restoreVaccinationReminders(tx *sql.Tx, ctx vaccinationContext, v *models.VaccinationDB) (uuid.NullUUID, error) {
	if len(v.ReminderSnapshot) == 0 {
		return uuid.NullUUID{}, nil
	}
	var snapshot models.VaccinationReminderSnapshot
	if err := json.Unmarshal(v.ReminderSnapshot, &snapshot); err != nil {
		return uuid.NullUUID{}, err
	}
	scheduled := v.ScheduledDate.Time
	future := func(date time.Time, timeOfDay string) bool {
		return localMoment(date, normalizeTimeOfDay(timeOfDay), ctx.loc).After(ctx.now)
	}
	reminders := models.VaccinationReminders{}
	if snapshot.AddReminder && future(scheduled, snapshot.ReminderTime) {
		add := true
		reminders = models.VaccinationReminders{AddReminder: &add, ReminderTime: &snapshot.ReminderTime, ReminderRepeat: &snapshot.ReminderRepeat}
	}
	for _, item := range snapshot.ExtraReminders {
		date, err := parseDateOnly(item.Date)
		if err != nil || date.After(scheduled) || !future(date, item.Time) {
			continue
		}
		reminders.ExtraReminders = append(reminders.ExtraReminders, item)
	}
	return createPlannedReminders(tx, ctx, v.PetID, v.ID, v.Name, scheduled, reminders)
}

// removeVaccinationTx мягко удаляет прививку и её факт и жёстко удаляет её
// напоминания.
func removeVaccinationTx(tx *sql.Tx, v *models.VaccinationDB) ([]string, error) {
	if err := database.SoftDeleteVaccinationWith(tx, v.ID); err != nil {
		return nil, err
	}
	if v.AdministeredEventID.Valid {
		if err := database.DeleteEventWith(tx, v.AdministeredEventID.UUID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return closeVaccinationReminders(tx, v)
}

// plannedSuccessor возвращает следующую запланированную прививку (nil, если
// следующей нет) и признак, что следующая уже сделана.
func plannedSuccessor(tx *sql.Tx, id uuid.UUID) (planned *models.VaccinationDB, done bool, err error) {
	successorID, err := database.GetVaccinationSuccessorIDWith(tx, id)
	if err != nil || successorID == uuid.Nil {
		return nil, false, err
	}
	successor, err := database.GetVaccinationByIDWith(tx, successorID, true)
	if err != nil {
		return nil, false, err
	}
	if !successor.IsPlanned() {
		return nil, true, nil
	}
	return successor, false, nil
}

// UncompleteVaccinationHandler обрабатывает POST /vaccinations/{id}/uncomplete:
// возвращает отмеченную прививку в запланированные.
func UncompleteVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	vaccination, err := database.GetVaccinationByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Ошибка получения прививки")
		return
	}
	if !resolvePetChildAccess(w, vaccination.PetID, userID, petNeedWrite, "Прививка не найдена") {
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	ctx := vaccinationContext{userID: userID, loc: loc, tz: r.URL.Query().Get("tz"), now: time.Now().UTC()}

	var link uuid.NullUUID
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		orphanKeys = nil
		locked, err := database.GetVaccinationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if locked.IsPlanned() || !locked.ScheduledDate.Valid {
			return vaccinationConflict("Отметку этой прививки отменить нельзя")
		}
		successor, successorDone, err := plannedSuccessor(tx, id)
		if err != nil {
			return err
		}
		if successorDone {
			return vaccinationConflict("Следующая прививка уже сделана")
		}
		if successor != nil {
			orphanKeys, err = removeVaccinationTx(tx, successor)
			if err != nil {
				return err
			}
		}
		if locked.AdministeredEventID.Valid {
			if err := database.DeleteEventWith(tx, locked.AdministeredEventID.UUID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		empty, emptyDate, emptySnapshot := sql.NullString{}, sql.NullTime{}, ""
		if err := database.UpdateVaccinationWith(tx, id, database.VaccinationUpdate{
			AdministeredDate: &emptyDate, AdministeredTime: &empty,
			Manufacturer: &empty, BatchNumber: &empty, BatchExpiresOn: &emptyDate, Clinic: &empty, Veterinarian: &empty,
			ReminderSnapshot: &emptySnapshot, AdministeredEventID: &uuid.NullUUID{},
		}); err != nil {
			return err
		}
		link, err = restoreVaccinationReminders(tx, ctx, locked)
		return err
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось отменить отметку")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusOK, models.UncompleteVaccinationResponse{ReminderPlanID: uuidStringPtr(link)})
}

// DeleteVaccinationHandler обрабатывает DELETE /vaccinations/{id}; с
// delete_planned_next=true удаляет и следующую запланированную прививку.
func DeleteVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	vaccination, err := database.GetVaccinationByIDForUpdate(id)
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Ошибка получения прививки")
		return
	}
	if !resolvePetChildAccess(w, vaccination.PetID, userID, petNeedWrite, "Прививка не найдена") {
		return
	}
	deleteNext := r.URL.Query().Get("delete_planned_next") == "true"

	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		orphanKeys = nil
		locked, err := database.GetVaccinationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if deleteNext {
			successor, _, err := plannedSuccessor(tx, id)
			if err != nil {
				return err
			}
			if successor != nil {
				orphanKeys, err = removeVaccinationTx(tx, successor)
				if err != nil {
					return err
				}
			}
		}
		keys, err := removeVaccinationTx(tx, locked)
		if err != nil {
			return err
		}
		orphanKeys = append(orphanKeys, keys...)
		return nil
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Ошибка удаления прививки")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	w.WriteHeader(http.StatusNoContent)
}
