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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Вакцинации — см. «Вакцинации — Backend»: список, создание (в том числе
// массовое), редактирование, отметка «выполнено», удаление, связанные
// вакцинации и повторы напоминания на следующую дату.

// vaccinationDefaultReminderTime — время напоминания на следующую дату по
// умолчанию.
const vaccinationDefaultReminderTime = models.VaccinationDefaultReminder

// vaccinationReminderTimeOfDay возвращает время суток напоминания на
// следующую дату 'HH:MM[:SS]' из запроса либо 09:00 по умолчанию.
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

// vaccinationMainReminder — результат синхронизации напоминания на следующую
// дату при PATCH.
type vaccinationMainReminder struct {
	// link — новое значение next_plan_id; nil — ссылку менять не нужно.
	link *uuid.NullUUID
	// exists — напоминание на следующую дату существует после операции;
	// timeOfDay — его время суток 'HH:MM'.
	exists     bool
	timeOfDay  string
	orphanKeys []string
}

// syncVaccinationMainReminder приводит настройки напоминания на дату
// следующей вакцинации в соответствие с PATCH — см. «Вакцинации — Backend»,
// раздел «Редактирование»:
//
//   - next_date очищена — настройки жёстко удаляются независимо от флага;
//   - add_reminder_on_next=false — настройки жёстко удаляются;
//   - add_reminder_on_next=true без next_date — настройки удаляются (не
//     ошибка);
//   - add_reminder_on_next=true, настроек нет — создаются новые (момент
//     обязан быть в будущем);
//   - переданы next_date или next_reminder_time, а расписание настроек
//     отличается от итогового момента — расписание переносится на него.
//
// Изменение названия (rename) обновляет value.name существующих настроек.
// next_reminder_repeat задаёт повтор (repeat != nil); значение, отличное от
// none, допустимо только когда напоминание существует после операции.
func syncVaccinationMainReminder(exec database.Executor, userID string, vaccination *models.VaccinationDB, req models.UpdateVaccinationRequest, effectiveNextDate sql.NullTime, repeat *sql.NullInt64, loc *time.Location, tz, name string, rename bool, now time.Time) (vaccinationMainReminder, error) {
	var existing *database.ReminderPlanFull
	if vaccination.NextPlanID.Valid {
		plan, lookupErr := database.GetReminderPlanForUserWith(exec, vaccination.NextPlanID.UUID, userID, true)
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
				return res, vaccinationBadRequest("Повтор напоминания допустим, только когда напоминание на следующую дату существует либо создаётся этим запросом")
			}
			return res, nil
		}
		if created {
			return res, nil
		}
		err := database.UpdateReminderPlanWith(exec, existing.ID, database.ReminderPlanUpdate{RepeatIntervalDays: repeat})
		return res, err
	}

	deleteExisting := func() (vaccinationMainReminder, error) {
		if existing == nil {
			return finish(vaccinationMainReminder{}, false)
		}
		keys, err := database.DeleteReminderPlanWith(exec, existing.ID)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		return finish(vaccinationMainReminder{link: &uuid.NullUUID{}, orphanKeys: keys}, false)
	}

	nextDateCleared := req.NextDate != nil && *req.NextDate == ""
	flag := req.AddReminderOnNext
	if nextDateCleared || (flag != nil && !*flag) || (flag != nil && *flag && !effectiveNextDate.Valid) {
		return deleteExisting()
	}

	if existing == nil {
		if flag == nil || !*flag {
			return finish(vaccinationMainReminder{}, false)
		}
		timeOfDay := vaccinationReminderTimeOfDay(req.NextReminderTime)
		var days sql.NullInt64
		if repeat != nil {
			days = *repeat
		}
		planID, err := createVaccinationReminderPlan(exec, models.ReminderSourceVaccination, userID, vaccination.PetID, vaccination.ID, effectiveNextDate.Time, timeOfDay, loc, tz, name, nil, days, now)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		return finish(vaccinationMainReminder{link: &uuid.NullUUID{UUID: planID, Valid: true}, exists: true, timeOfDay: timeOfDay}, true)
	}

	timeOfDay := extraPlanTimeOfDay(existing.ReminderPlanDB)
	if req.NextReminderTime != nil && *req.NextReminderTime != "" {
		timeOfDay = normalizeTimeOfDay(*req.NextReminderTime)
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

	scheduleTouched := req.NextDate != nil || (req.NextReminderTime != nil && *req.NextReminderTime != "")
	if scheduleTouched && effectiveNextDate.Valid && !extraPlanMatches(existing.ReminderPlanDB, effectiveNextDate.Time, timeOfDay) {
		keys, err := rescheduleVaccinationReminderPlan(exec, existing.ReminderPlanDB, effectiveNextDate.Time, timeOfDay, loc, tz, now)
		if err != nil {
			return vaccinationMainReminder{}, err
		}
		res.orphanKeys = keys
	}
	return finish(res, false)
}

// closeVaccinationReminders жёстко удаляет настройки напоминания на
// следующую дату и все дополнительные напоминания вакцинации вместе с их
// напоминаниями. Возвращает ключи объектов S3 без ссылок.
func closeVaccinationReminders(tx *sql.Tx, vaccination *models.VaccinationDB) ([]string, error) {
	var orphanKeys []string
	if vaccination.NextPlanID.Valid {
		keys, err := database.DeleteReminderPlanWith(tx, vaccination.NextPlanID.UUID)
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

// linkPreviousVaccination выполняет связывание с предыдущей вакцинацией (см.
// «Вакцинации — Backend», «Связанная вакцинация»): предыдущая должна
// существовать (иначе 404), принадлежать тому же питомцу и не создавать цикл
// (иначе 400), не иметь другого продолжения (иначе 409). Если она не
// завершена, она завершается: удаляются её напоминания, очищаются next_date и
// next_plan_id, записываются completed_at = now и completed_on =
// administeredDate. selfID — id редактируемой вакцинации (uuid.Nil при
// создании). Возвращает ключи объектов S3 без ссылок.
func linkPreviousVaccination(tx *sql.Tx, selfID, petID, previousID uuid.UUID, administeredDate time.Time, now time.Time) ([]string, error) {
	if previousID == selfID {
		return nil, vaccinationBadRequest("Вакцинация не может быть связана сама с собой")
	}
	previous, err := database.GetVaccinationByIDWith(tx, previousID, true)
	if err != nil {
		return nil, err
	}
	if previous.PetID != petID {
		return nil, vaccinationBadRequest("Связанная вакцинация должна принадлежать тому же питомцу")
	}

	// Цепочка, начатая с указанной вакцинации, не должна приводить к
	// редактируемой записи.
	if selfID != uuid.Nil {
		current := previousID
		for steps := 0; steps < 10000; steps++ {
			link, err := database.GetVaccinationChainLinkWith(tx, current)
			if err == sql.ErrNoRows {
				break
			}
			if err != nil {
				return nil, err
			}
			if !link.PreviousID.Valid {
				break
			}
			if link.PreviousID.UUID == selfID {
				return nil, vaccinationBadRequest("Связь вакцинаций образует цикл")
			}
			current = link.PreviousID.UUID
		}
	}

	taken, err := database.HasVaccinationSuccessorWith(tx, previousID, selfID)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, vaccinationConflict("У указанной предыдущей вакцинации уже есть продолжение")
	}

	if previous.CompletedAt.Valid {
		return nil, nil
	}
	keys, err := closeVaccinationReminders(tx, previous)
	if err != nil {
		return nil, err
	}
	if err := database.CompleteVaccinationWith(tx, previous.ID, now, administeredDate); err != nil {
		return nil, err
	}
	return keys, nil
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
		ID:                 v.ID.String(),
		PetID:              v.PetID.String(),
		Name:               v.Name,
		AdministeredDate:   v.AdministeredDate.Format("2006-01-02"),
		AdministeredTime:   text(v.AdministeredTime),
		NextDate:           date(v.NextDate),
		NextReminderRepeat: models.VaccinationRepeatNone,
		CompletedOn:        date(v.CompletedOn),
		HasSuccessor:       v.HasSuccessor,
		Manufacturer:       text(v.Manufacturer),
		BatchNumber:        text(v.BatchNumber),
		BatchExpiresOn:     date(v.BatchExpiresOn),
		Clinic:             text(v.Clinic),
		Veterinarian:       text(v.Veterinarian),
		ExtraReminders:     extraReminders,
		FilesCount:         filesCount,
	}
	if v.NextPlanID.Valid {
		s := v.NextPlanID.UUID.String()
		resp.NextPlanID = &s
		resp.NextReminderTime = text(v.NextReminderTime)
		resp.NextReminderRepeat = models.VaccinationRepeatFromDays(v.NextReminderRepeatDays)
	}
	if v.CompletedAt.Valid {
		s := v.CompletedAt.Time.UTC().Format(time.RFC3339)
		resp.CompletedAt = &s
	}
	if v.PreviousVaccinationID.Valid {
		s := v.PreviousVaccinationID.UUID.String()
		resp.PreviousVaccinationID = &s
	}
	if v.AdministeredEventID.Valid {
		s := v.AdministeredEventID.UUID.String()
		resp.AdministeredEventID = &s
	}
	return resp
}

// validateVaccinationDetails проверяет поля сведений о вакцине: длины и
// формат batch_expires_on.
func validateVaccinationDetails(manufacturer, batchNumber, batchExpiresOn, clinic, veterinarian *string) string {
	limited := []struct {
		name  string
		value *string
		max   int
	}{
		{"manufacturer", manufacturer, models.VaccinationDetailMaxLen},
		{"batch_number", batchNumber, models.VaccinationBatchNumberMax},
		{"clinic", clinic, models.VaccinationDetailMaxLen},
		{"veterinarian", veterinarian, models.VaccinationDetailMaxLen},
	}
	for _, field := range limited {
		if field.value != nil && utf8.RuneCountInString(*field.value) > field.max {
			return "Поле " + field.name + " превышает допустимую длину"
		}
	}
	if batchExpiresOn != nil && *batchExpiresOn != "" && !isValidDateOnly(*batchExpiresOn) {
		return "Некорректный формат batch_expires_on, ожидается YYYY-MM-DD"
	}
	return ""
}

// validateVaccinationRepeat проверяет значение next_reminder_repeat.
func validateVaccinationRepeat(repeat *string) string {
	if repeat == nil {
		return ""
	}
	if _, ok := models.VaccinationRepeatDays(*repeat); !ok {
		return "Некорректное значение next_reminder_repeat"
	}
	return ""
}

func validateCreateVaccinationRequest(req models.CreateVaccinationRequest) string {
	if strings.TrimSpace(req.Name) == "" {
		return "Поле name обязательно"
	}
	if utf8.RuneCountInString(req.Name) > models.VaccinationNameMaxLen {
		return "Поле name превышает допустимую длину"
	}
	if req.AdministeredDate == "" || !isValidDateOnly(req.AdministeredDate) {
		return "Некорректный формат administered_date, ожидается YYYY-MM-DD"
	}
	hasNextDate := req.NextDate != nil && *req.NextDate != ""
	if hasNextDate && !isValidDateOnly(*req.NextDate) {
		return "Некорректный формат next_date, ожидается YYYY-MM-DD"
	}
	if req.AdministeredTime != nil && *req.AdministeredTime != "" && !isValidTimeOfDay(*req.AdministeredTime) {
		return "Некорректный формат administered_time, ожидается HH:MM[:SS]"
	}
	if req.NextReminderTime != nil && *req.NextReminderTime != "" && !isValidTimeOfDay(*req.NextReminderTime) {
		return "Некорректный формат next_reminder_time, ожидается HH:MM[:SS]"
	}
	if msg := validateVaccinationRepeat(req.NextReminderRepeat); msg != "" {
		return msg
	}
	if req.NextReminderRepeat != nil && *req.NextReminderRepeat != "" && *req.NextReminderRepeat != models.VaccinationRepeatNone {
		if !hasNextDate || req.AddReminderOnNext == nil || !*req.AddReminderOnNext {
			return "Повтор напоминания допустим, только когда напоминание на следующую дату создаётся этим запросом"
		}
	}
	if msg := validateVaccinationDetails(req.Manufacturer, req.BatchNumber, req.BatchExpiresOn, req.Clinic, req.Veterinarian); msg != "" {
		return msg
	}
	if req.PreviousVaccinationID != nil && *req.PreviousVaccinationID != "" {
		if _, err := uuid.Parse(*req.PreviousVaccinationID); err != nil {
			return "Поле previous_vaccination_id должно быть UUID"
		}
	}
	if msg := validateVaccinationExtraReminderItems(req.ExtraReminders, false); msg != "" {
		return msg
	}
	if len(req.ExtraReminders) > 0 && !hasNextDate {
		return "Дополнительные напоминания допускаются только при заданной next_date"
	}
	return ""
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

// vaccinationCreateParams — входные данные создания одной вакцинации.
type vaccinationCreateParams struct {
	userID         string
	petID          uuid.UUID
	req            models.CreateVaccinationRequest
	loc            *time.Location
	tz             string
	now            time.Time
	idempotencyKey string
}

// vaccinationCreateResult — результат создания одной вакцинации.
type vaccinationCreateResult struct {
	id                  uuid.UUID
	administeredEventID uuid.NullUUID
	nextPlanID          uuid.NullUUID
	orphanKeys          []string
}

// createVaccinationTx создаёт вакцинацию, факт на дату введения, напоминание
// на следующую дату (с повтором), дополнительные напоминания и связь с
// предыдущей вакцинацией в переданной транзакции (шаги 3–7 создания).
func createVaccinationTx(tx *sql.Tx, p vaccinationCreateParams) (vaccinationCreateResult, error) {
	var result vaccinationCreateResult
	req := p.req
	administeredDate, _ := parseDateOnly(req.AdministeredDate)

	insert, err := database.VaccinationInsertFromRequest(p.petID, p.userID, req)
	if err != nil {
		return result, err
	}
	insert.IdempotencyKey = p.idempotencyKey

	// Связанная вакцинация проверяется и завершается до вставки: 404/400/409
	// отклоняют создание целиком.
	if req.PreviousVaccinationID != nil && *req.PreviousVaccinationID != "" {
		previousID, _ := uuid.Parse(*req.PreviousVaccinationID)
		keys, err := linkPreviousVaccination(tx, uuid.Nil, p.petID, previousID, administeredDate, p.now)
		if err != nil {
			return result, err
		}
		result.orphanKeys = append(result.orphanKeys, keys...)
		insert.PreviousID = uuid.NullUUID{UUID: previousID, Valid: true}
	}

	if !req.SkipAdministeredEvent {
		factID, err := createVaccinationFact(tx, p.userID, p.petID, administeredDate, insert.AdministeredTime, p.loc, req.Name, p.now)
		if err != nil {
			return result, err
		}
		result.administeredEventID = uuid.NullUUID{UUID: factID, Valid: true}
		insert.AdministeredEventID = result.administeredEventID
	}

	id, err := database.InsertVaccinationWith(tx, insert)
	if err != nil {
		return result, err
	}
	result.id = id

	if req.NextDate == nil || *req.NextDate == "" {
		return result, nil
	}
	nextDate, _ := parseDateOnly(*req.NextDate)
	if req.AddReminderOnNext != nil && *req.AddReminderOnNext {
		repeat, _ := models.VaccinationRepeatDays(derefString(req.NextReminderRepeat))
		planID, err := createVaccinationReminderPlan(tx, models.ReminderSourceVaccination, p.userID, p.petID, id, nextDate, vaccinationReminderTimeOfDay(req.NextReminderTime), p.loc, p.tz, req.Name, nil, repeat, p.now)
		if err != nil {
			return result, err
		}
		result.nextPlanID = uuid.NullUUID{UUID: planID, Valid: true}
	}
	if err := createVaccinationExtraReminders(tx, p.userID, p.petID, id, req.ExtraReminders, p.loc, p.tz, req.Name, nextDate, p.now); err != nil {
		return result, err
	}
	if result.nextPlanID.Valid {
		if err := database.SetVaccinationLinksWith(tx, id, result.administeredEventID, result.nextPlanID); err != nil {
			return result, err
		}
	}
	return result, nil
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
	if replayVetPassportCreate(w, database.VaccinationTable, petID, idempotencyKey) {
		return
	}

	now := time.Now().UTC()

	// Моменты дополнительных напоминаний проверяются после повтора по
	// Idempotency-Key: повтор запроса, чьи моменты уже прошли, обязан
	// вернуть id созданной прививки, а не 400.
	if err := validateCreateVaccinationExtraReminders(req, loc, now); err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививку")
		return
	}

	// Факт на дату введения (если не skip_administered_event), прививка и
	// настройки напоминаний создаются в одной транзакции: проигравший гонку
	// параллельных запросов с одним Idempotency-Key не оставляет после себя
	// ни фактов, ни напоминаний.
	var result vaccinationCreateResult
	err := database.RunInTx(func(tx *sql.Tx) error {
		created, err := createVaccinationTx(tx, vaccinationCreateParams{
			userID: userID, petID: petID, req: req, loc: loc, tz: tz, now: now, idempotencyKey: idempotencyKey,
		})
		result = created
		return err
	})
	if err != nil {
		if database.IsUniqueViolation(err) {
			if idempotencyKey != "" && replayVetPassportCreate(w, database.VaccinationTable, petID, idempotencyKey) {
				return
			}
			if req.PreviousVaccinationID != nil && *req.PreviousVaccinationID != "" {
				writeError(w, http.StatusConflict, openapi.CONFLICT, "У указанной предыдущей вакцинации уже есть продолжение")
				return
			}
		}
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививку")
		return
	}
	deleteOrphanedObjects(r.Context(), result.orphanKeys)

	writeJSON(w, http.StatusCreated, models.VaccinationCreatedResponse{
		ID:                 result.id.String(),
		VaccinationLinkIDs: vaccinationLinkIDs(result.administeredEventID, result.nextPlanID),
	})
}

// CreateVaccinationBulkHandler обрабатывает POST /vaccinations/bulk — одна и
// та же вакцинация для нескольких питомцев пользователя: независимые записи,
// запрос атомарный.
func CreateVaccinationBulkHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	var req models.CreateVaccinationBulkRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(body, &rawFields); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	for _, forbidden := range []string{"skip_administered_event", "previous_vaccination_id"} {
		if _, present := rawFields[forbidden]; present {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле "+forbidden+" не допускается при массовом создании")
			return
		}
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey != "" && !isValidUUIDv4(idempotencyKey) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Заголовок Idempotency-Key должен быть валидным UUID v4")
		return
	}

	if len(req.PetIDs) == 0 || len(req.PetIDs) > models.VaccinationBulkMaxPets {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_ids должно содержать от 1 до 10 питомцев")
		return
	}
	petIDs := make([]uuid.UUID, 0, len(req.PetIDs))
	seenPets := make(map[uuid.UUID]bool, len(req.PetIDs))
	for _, raw := range req.PetIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_ids должно содержать UUID")
			return
		}
		if seenPets[id] {
			writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Поле pet_ids не должно содержать повторов")
			return
		}
		seenPets[id] = true
		petIDs = append(petIDs, id)
	}

	if msg := validateCreateVaccinationRequest(req.CreateVaccinationRequest); msg != "" {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	// Доступ проверяется по всему набору: недоступный, чужой либо мягко
	// удалённый питомец — 404 (приоритетнее), иначе роль view — 403.
	accessible, err := database.GetAccessiblePetsWith(database.DB, userID, petIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка получения питомца")
		return
	}
	for _, id := range petIDs {
		pet, found := accessible[id]
		if !found || pet.Deleted {
			writeError(w, http.StatusNotFound, openapi.NOTFOUND, "Питомец "+id.String()+" не найден")
			return
		}
	}
	for _, id := range petIDs {
		if !database.CanWriteRole(accessible[id].Role) {
			writeForbidden(w)
			return
		}
	}

	// Повтор с тем же Idempotency-Key: для питомцев, у которых запись уже
	// создана, возвращается её id, новые записи не создаются.
	existing := make(map[uuid.UUID]uuid.UUID, len(petIDs))
	if idempotencyKey != "" {
		for _, id := range petIDs {
			existingID, err := database.GetVetPassportEntityIDByIdempotencyKeyOrNil(database.VaccinationTable, id, idempotencyKey)
			if err != nil {
				writeError(w, http.StatusInternalServerError, openapi.INTERNALERROR, "Ошибка проверки idempotency key")
				return
			}
			if existingID != uuid.Nil {
				existing[id] = existingID
			}
		}
	}
	replayItems := func(created map[uuid.UUID]vaccinationCreateResult) models.VaccinationBulkResponse {
		items := make([]models.VaccinationBulkItemResponse, 0, len(petIDs))
		for _, id := range petIDs {
			if result, ok := created[id]; ok {
				items = append(items, models.VaccinationBulkItemResponse{
					PetID: id.String(), ID: result.id.String(),
					VaccinationLinkIDs: vaccinationLinkIDs(result.administeredEventID, result.nextPlanID),
				})
				continue
			}
			items = append(items, models.VaccinationBulkItemResponse{PetID: id.String(), ID: existing[id].String()})
		}
		return models.VaccinationBulkResponse{Items: items}
	}
	if len(existing) == len(petIDs) {
		writeJSON(w, http.StatusCreated, replayItems(nil))
		return
	}

	now := time.Now().UTC()
	if err := validateCreateVaccinationExtraReminders(req.CreateVaccinationRequest, loc, now); err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививки")
		return
	}

	created := make(map[uuid.UUID]vaccinationCreateResult, len(petIDs))
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		created = make(map[uuid.UUID]vaccinationCreateResult, len(petIDs))
		orphanKeys = nil
		for _, id := range petIDs {
			if _, done := existing[id]; done {
				continue
			}
			result, err := createVaccinationTx(tx, vaccinationCreateParams{
				userID: userID, petID: id, req: req.CreateVaccinationRequest, loc: loc, tz: tz, now: now, idempotencyKey: idempotencyKey,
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
			// Гонка параллельных запросов с одним ключом: запись уже
			// создана конкурентным запросом.
			raced := make(map[uuid.UUID]uuid.UUID, len(petIDs))
			for _, id := range petIDs {
				existingID, lookupErr := database.GetVetPassportEntityIDByIdempotencyKeyOrNil(database.VaccinationTable, id, idempotencyKey)
				if lookupErr == nil && existingID != uuid.Nil {
					raced[id] = existingID
				}
			}
			if len(raced) == len(petIDs) {
				existing = raced
				writeJSON(w, http.StatusCreated, replayItems(nil))
				return
			}
		}
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось создать прививки")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusCreated, replayItems(created))
}

// vaccinationLinkIDs преобразует ссылки на связанные записи в тело ответа
// (невалидная ссылка — null).
func vaccinationLinkIDs(administered, nextPlan uuid.NullUUID) models.VaccinationLinkIDs {
	toPtr := func(id uuid.NullUUID) *string {
		if !id.Valid {
			return nil
		}
		s := id.UUID.String()
		return &s
	}
	return models.VaccinationLinkIDs{AdministeredEventID: toPtr(administered), NextPlanID: toPtr(nextPlan)}
}

// VaccinationByIDHandler обрабатывает /vaccinations/{id}: GET/PATCH/DELETE и
// POST /vaccinations/{id}/complete.
func VaccinationByIDHandler(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDFromPath(r, "/vaccinations/")
	if err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректный id прививки")
		return
	}
	segments := pathSegments(r, "/vaccinations/")
	if len(segments) == 2 && segments[1] == "complete" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, openapi.BADREQUEST, "Method not allowed")
			return
		}
		CompleteVaccinationHandler(w, r, id)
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
		{"next_date", &req.NextDate},
		{"administered_time", &req.AdministeredTime},
		{"previous_vaccination_id", &req.PreviousVaccinationID},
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
	if req.AdministeredDate != nil && !isValidDateOnly(*req.AdministeredDate) {
		return "Некорректный формат administered_date, ожидается YYYY-MM-DD"
	}
	if req.NextDate != nil && *req.NextDate != "" && !isValidDateOnly(*req.NextDate) {
		return "Некорректный формат next_date, ожидается YYYY-MM-DD"
	}
	if req.AdministeredTime != nil && *req.AdministeredTime != "" && !isValidTimeOfDay(*req.AdministeredTime) {
		return "Некорректный формат administered_time, ожидается HH:MM[:SS]"
	}
	if req.NextReminderTime != nil && *req.NextReminderTime != "" && !isValidTimeOfDay(*req.NextReminderTime) {
		return "Некорректный формат next_reminder_time, ожидается HH:MM[:SS]"
	}
	if msg := validateVaccinationRepeat(req.NextReminderRepeat); msg != "" {
		return msg
	}
	if msg := validateVaccinationDetails(req.Manufacturer, req.BatchNumber, req.BatchExpiresOn, req.Clinic, req.Veterinarian); msg != "" {
		return msg
	}
	if req.PreviousVaccinationID != nil && *req.PreviousVaccinationID != "" {
		if _, err := uuid.Parse(*req.PreviousVaccinationID); err != nil {
			return "Поле previous_vaccination_id должно быть UUID"
		}
	}
	if req.ExtraReminders != nil {
		if msg := validateVaccinationExtraReminderItems(*req.ExtraReminders, true); msg != "" {
			return msg
		}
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
	if shift && (req.NextDate == nil || *req.NextDate == "" || req.ExtraReminders != nil) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "shift_extra_reminders допустим только вместе со сменой next_date и без extra_reminders")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")

	var repeat *sql.NullInt64
	if req.NextReminderRepeat != nil {
		days, _ := models.VaccinationRepeatDays(*req.NextReminderRepeat)
		repeat = &days
	}

	effectiveName := vaccination.Name
	if req.Name != nil {
		effectiveName = *req.Name
	}
	rename := req.Name != nil

	effectiveAdministeredDate := vaccination.AdministeredDate
	if req.AdministeredDate != nil {
		effectiveAdministeredDate, _ = parseDateOnly(*req.AdministeredDate)
	}
	now := time.Now().UTC()
	currentAdministered, currentNext := vaccination.AdministeredEventID, vaccination.NextPlanID
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		orphanKeys = nil
		locked, err := database.GetVaccinationByIDWith(tx, id, true)
		if err != nil {
			return err
		}

		// Итоговая дата следующей вакцинации.
		effectiveNextDate := locked.NextDate
		if req.NextDate != nil {
			effectiveNextDate = nullDateOf(req.NextDate)
		}
		nextChanged := effectiveNextDate.Valid != locked.NextDate.Valid ||
			(effectiveNextDate.Valid && !effectiveNextDate.Time.Equal(locked.NextDate.Time))
		if shift && !(nextChanged && effectiveNextDate.Valid) {
			return vaccinationBadRequest("shift_extra_reminders допустим только вместе со сменой next_date на другое непустое значение")
		}

		// Итоговое время суток введения: переданное значение (в том числе
		// null — время не указано) либо хранимое в вакцинации.
		effectiveAdministeredTime := locked.AdministeredTime
		administeredTimeProvided := req.AdministeredTime != nil
		var administeredTimeUpdate *sql.NullString
		if administeredTimeProvided {
			effectiveAdministeredTime = database.VaccinationTimeOfDay(req.AdministeredTime)
			if effectiveAdministeredTime != locked.AdministeredTime {
				administeredTimeUpdate = &effectiveAdministeredTime
			}
		}

		// Связанная вакцинация: смена связи закрывает новую предыдущую,
		// снятие связи ничего не переоткрывает.
		var previousUpdate *uuid.NullUUID
		if req.PreviousVaccinationID != nil {
			if *req.PreviousVaccinationID == "" {
				previousUpdate = &uuid.NullUUID{}
			} else {
				previousID, _ := uuid.Parse(*req.PreviousVaccinationID)
				if !locked.PreviousVaccinationID.Valid || locked.PreviousVaccinationID.UUID != previousID {
					keys, err := linkPreviousVaccination(tx, id, locked.PetID, previousID, effectiveAdministeredDate, now)
					if err != nil {
						return err
					}
					orphanKeys = append(orphanKeys, keys...)
					previousUpdate = &uuid.NullUUID{UUID: previousID, Valid: true}
				}
			}
		}

		administeredLink, err := syncVaccinationFact(tx, userID, locked.PetID, locked.AdministeredEventID, effectiveAdministeredDate, req.AdministeredDate != nil, effectiveAdministeredTime, administeredTimeProvided, rename, loc, effectiveName, now)
		if err != nil {
			return err
		}
		// Дополнительные напоминания читаются до изменения основного: у
		// только что созданных настроек напоминания на следующую дату ссылка
		// next_plan_id в строке прививки ещё не записана.
		existingExtras, err := database.ListVaccinationExtraPlansWith(tx, []uuid.UUID{id}, true)
		if err != nil {
			return err
		}
		main, err := syncVaccinationMainReminder(tx, userID, locked, req, effectiveNextDate, repeat, loc, tz, effectiveName, rename, now)
		if err != nil {
			return err
		}
		orphanKeys = append(orphanKeys, main.orphanKeys...)

		extraKeys, err := syncVaccinationExtraReminders(tx, vaccinationExtraSyncInput{
			userID: userID, vaccination: locked, req: req, existing: existingExtras,
			effectiveNextDate: effectiveNextDate, oldNextDate: locked.NextDate, nextChanged: nextChanged, shift: shift,
			hasMain: main.exists, mainTime: main.timeOfDay, rename: rename, name: effectiveName,
			loc: loc, tz: tz, now: now,
		})
		if err != nil {
			return err
		}
		orphanKeys = append(orphanKeys, extraKeys...)

		upd := database.VaccinationUpdate{
			Name:                req.Name,
			AdministeredTime:    administeredTimeUpdate,
			PreviousID:          previousUpdate,
			AdministeredEventID: administeredLink,
			NextPlanID:          main.link,
		}
		if req.AdministeredDate != nil {
			upd.AdministeredDate = &effectiveAdministeredDate
		}
		if req.NextDate != nil {
			next := nullDateOf(req.NextDate)
			upd.NextDate = &next
			// Заданная next_date делает завершённую вакцинацию снова
			// активной.
			if next.Valid && locked.CompletedAt.Valid {
				upd.CompletedAt = &sql.NullTime{}
				upd.CompletedOn = &sql.NullTime{}
			}
		}
		if req.Manufacturer != nil {
			value := nullStringOf(req.Manufacturer)
			upd.Manufacturer = &value
		}
		if req.BatchNumber != nil {
			value := nullStringOf(req.BatchNumber)
			upd.BatchNumber = &value
		}
		if req.BatchExpiresOn != nil {
			value := nullDateOf(req.BatchExpiresOn)
			upd.BatchExpiresOn = &value
		}
		if req.Clinic != nil {
			value := nullStringOf(req.Clinic)
			upd.Clinic = &value
		}
		if req.Veterinarian != nil {
			value := nullStringOf(req.Veterinarian)
			upd.Veterinarian = &value
		}
		if err := database.UpdateVaccinationWith(tx, id, upd); err != nil {
			return err
		}

		// nil от sync-функций — ссылка не менялась, остаётся прежней.
		currentAdministered, currentNext = locked.AdministeredEventID, locked.NextPlanID
		if administeredLink != nil {
			currentAdministered = *administeredLink
		}
		if main.link != nil {
			currentNext = *main.link
		}
		return nil
	})
	if err != nil {
		if database.IsUniqueViolation(err) && req.PreviousVaccinationID != nil && *req.PreviousVaccinationID != "" {
			writeError(w, http.StatusConflict, openapi.CONFLICT, "У указанной предыдущей вакцинации уже есть продолжение")
			return
		}
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось обновить прививку")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusOK, vaccinationLinkIDs(currentAdministered, currentNext))
}

// CompleteVaccinationHandler обрабатывает POST /vaccinations/{id}/complete —
// отметку «следующая вакцинация выполнена» без захода в календарь.
func CompleteVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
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

	var req models.CompleteVaccinationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, openapi.BADREQUEST, "Некорректное тело запроса")
		return
	}
	if req.PerformedDate == "" || !isValidDateOnly(req.PerformedDate) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_date, ожидается YYYY-MM-DD")
		return
	}
	if req.PerformedTime != nil && *req.PerformedTime != "" && !isValidTimeOfDay(*req.PerformedTime) {
		writeError(w, http.StatusBadRequest, openapi.VALIDATIONERROR, "Некорректный формат performed_time, ожидается HH:MM[:SS]")
		return
	}
	loc, ok := parseTimeZoneParam(w, r)
	if !ok {
		return
	}
	performedDate, _ := parseDateOnly(req.PerformedDate)
	performedTime := database.VaccinationTimeOfDay(req.PerformedTime)
	now := time.Now().UTC()

	var factID uuid.UUID
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		locked, err := database.GetVaccinationByIDWith(tx, id, true)
		if err != nil {
			return err
		}
		if locked.CompletedAt.Valid || !locked.NextDate.Valid {
			return vaccinationConflict("Вакцинация уже завершена либо не имеет даты следующей вакцинации")
		}
		eventDate, hasTime, err := vaccinationFactFields(performedDate, performedTime, loc, now, "Дата выполнения вакцинации не может быть в будущем")
		if err != nil {
			return err
		}
		value, err := vaccinationEventValue(locked.Name, nil)
		if err != nil {
			return err
		}
		factID, err = database.InsertEventWith(tx, userID, []uuid.UUID{locked.PetID}, models.EventFields{
			Date:     eventDateString(eventDate),
			Type:     "vaccination",
			Value:    value,
			DateOnly: !hasTime,
		}, "")
		if err != nil {
			return err
		}
		orphanKeys, err = closeVaccinationReminders(tx, locked)
		if err != nil {
			return err
		}
		return database.CompleteVaccinationWith(tx, id, now, performedDate)
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Не удалось отметить вакцинацию выполненной")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)

	writeJSON(w, http.StatusOK, models.CompleteVaccinationResponse{FactEventID: factID.String()})
}

func DeleteVaccinationHandler(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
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

	// Удаление прививки мягко удаляет связанный факт на дату введения и
	// жёстко удаляет настройки напоминания на следующую дату и настройки
	// дополнительных напоминаний (см.
	// «Вакцинации — Backend», раздел «Удаление») — в одной транзакции.
	var orphanKeys []string
	err = database.RunInTx(func(tx *sql.Tx) error {
		if err := database.SoftDeleteVaccinationWith(tx, id); err != nil {
			return err
		}
		if vaccination.AdministeredEventID.Valid {
			if err := database.DeleteEventWith(tx, vaccination.AdministeredEventID.UUID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		keys, err := closeVaccinationReminders(tx, vaccination)
		if err != nil {
			return err
		}
		orphanKeys = keys
		return nil
	})
	if err != nil {
		writeVetPassportTxError(w, err, "Прививка не найдена", "Ошибка удаления прививки")
		return
	}
	deleteOrphanedObjects(r.Context(), orphanKeys)
	w.WriteHeader(http.StatusNoContent)
}
