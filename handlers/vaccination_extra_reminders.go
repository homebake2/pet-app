package handlers

import (
	"database/sql"
	"net/http"
	"sort"
	"time"

	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"

	"github.com/google/uuid"
)

// Дополнительные напоминания вакцинации — см. «Вакцинации — Backend»: это
// обычные настройки напоминания (source = vaccination_extra, source_id = id
// вакцинации, разовое расписание, одно напоминание); напоминание на
// следующую вакцинацию — source = vaccination, id = vaccination.next_plan_id.
// Отдельной таблицы для дополнительных нет.

func vaccinationBadRequest(msg string) error {
	return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
}

func vaccinationConflict(msg string) error {
	return newReminderHTTPError(http.StatusConflict, openapi.CONFLICT, msg)
}

// validateVaccinationExtraReminderItems проверяет формат элементов
// extra_reminders: не более пяти, дата YYYY-MM-DD и время HH:MM[:SS]
// обязательны, plan_id (если разрешён) — UUID и не повторяется.
func validateVaccinationExtraReminderItems(items []models.VaccinationExtraReminderRequest, allowPlanID bool) string {
	if len(items) > models.VaccinationExtraRemindersMax {
		return "Дополнительных напоминаний вакцинации не может быть больше пяти"
	}
	seenPlans := make(map[string]bool, len(items))
	for _, item := range items {
		if !isValidDateOnly(item.Date) {
			return "Некорректный формат date дополнительного напоминания, ожидается YYYY-MM-DD"
		}
		if item.Time == "" || !isValidTimeOfDay(item.Time) {
			return "Некорректный формат time дополнительного напоминания, ожидается HH:MM[:SS]"
		}
		if item.PlanID == nil || *item.PlanID == "" {
			continue
		}
		if !allowPlanID {
			return "Поле plan_id дополнительного напоминания не допускается при создании"
		}
		if _, err := uuid.Parse(*item.PlanID); err != nil {
			return "Поле plan_id дополнительного напоминания должно быть UUID"
		}
		if seenPlans[*item.PlanID] {
			return "plan_id дополнительных напоминаний не должны повторяться"
		}
		seenPlans[*item.PlanID] = true
	}
	return ""
}

// vaccinationExtraMoment — итоговое дополнительное напоминание для проверки
// правил момента. fresh — оно создаётся либо переносится этим запросом.
type vaccinationExtraMoment struct {
	date   time.Time
	moment time.Time
	fresh  bool
}

// validateVaccinationExtraMoments проверяет итоговый набор дополнительных
// напоминаний: создаваемые и переносимые — строго в будущем; дата создаваемых
// и переносимых (а при изменении next_date — всех) не позже next_date;
// моменты всех напоминаний вакцинации различны (напоминание на следующую дату
// учитывается, если оно есть: mainMoment != nil).
func validateVaccinationExtraMoments(extras []vaccinationExtraMoment, nextDate time.Time, mainMoment *time.Time, nextChanged bool, now time.Time) error {
	seen := make(map[int64]bool, len(extras)+1)
	if mainMoment != nil {
		seen[mainMoment.Unix()] = true
	}
	for _, e := range extras {
		if e.fresh && !e.moment.After(now) {
			return vaccinationBadRequest("Момент дополнительного напоминания должен быть в будущем")
		}
		if (e.fresh || nextChanged) && e.date.After(nextDate) {
			return vaccinationBadRequest("Дата дополнительного напоминания не может быть позже даты следующей вакцинации")
		}
		key := e.moment.Unix()
		if seen[key] {
			return vaccinationBadRequest("Моменты напоминаний вакцинации не должны совпадать")
		}
		seen[key] = true
	}
	return nil
}

// extraPlanTimeOfDay возвращает время суток настроек дополнительного
// напоминания.
func extraPlanTimeOfDay(plan models.ReminderPlanDB) string {
	if len(plan.Times) == 0 {
		return "00:00"
	}
	return normalizeTimeOfDay(plan.Times[0])
}

// extraPlanMatches сообщает, что разовое расписание настроек уже совпадает с
// переданными датой и временем суток.
func extraPlanMatches(plan models.ReminderPlanDB, date time.Time, timeOfDay string) bool {
	return plan.StartDate.Format("2006-01-02") == date.Format("2006-01-02") &&
		extraPlanTimeOfDay(plan) == normalizeTimeOfDay(timeOfDay)
}

// createVaccinationExtraReminders создаёт настройки дополнительных
// напоминаний (по одному напоминанию в каждых) типа vaccination со значением
// {name, vaccination_date}, где vaccination_date — дата следующей вакцинации
// (nextDate). Моменты проверены вызывающим кодом
// (validateVaccinationExtraMoments).
func createVaccinationExtraReminders(exec database.Executor, userID string, petID, vaccinationID uuid.UUID, items []models.VaccinationExtraReminderRequest, loc *time.Location, tz, name string, nextDate time.Time, now time.Time) error {
	for _, item := range items {
		date, _ := parseDateOnly(item.Date)
		timeOfDay := normalizeTimeOfDay(item.Time)
		if _, err := createVaccinationReminderPlan(exec, models.ReminderSourceVaccinationExtra, userID, petID, vaccinationID, date, timeOfDay, loc, tz, name, &nextDate, sql.NullInt64{}, now); err != nil {
			return err
		}
	}
	return nil
}

// validateCreateVaccinationExtraReminders проверяет дополнительные
// напоминания при создании: допустимы только при next_date; моменты строго в
// будущем, дата не позже next_date, моменты различны (с напоминанием на
// следующую дату — если оно создаётся).
func validateCreateVaccinationExtraReminders(req models.CreateVaccinationRequest, loc *time.Location, now time.Time) error {
	if len(req.ExtraReminders) == 0 {
		return nil
	}
	nextDate, _ := parseDateOnly(*req.NextDate)
	var mainMoment *time.Time
	if req.AddReminderOnNext != nil && *req.AddReminderOnNext {
		moment := localMoment(nextDate, vaccinationReminderTimeOfDay(req.NextReminderTime), loc)
		mainMoment = &moment
	}
	extras := make([]vaccinationExtraMoment, 0, len(req.ExtraReminders))
	for _, item := range req.ExtraReminders {
		date, _ := parseDateOnly(item.Date)
		extras = append(extras, vaccinationExtraMoment{date: date, moment: localMoment(date, normalizeTimeOfDay(item.Time), loc), fresh: true})
	}
	return validateVaccinationExtraMoments(extras, nextDate, mainMoment, true, now)
}

// vaccinationExtraSyncInput — входные данные синхронизации дополнительных
// напоминаний при PATCH.
type vaccinationExtraSyncInput struct {
	userID      string
	vaccination *models.VaccinationDB
	req         models.UpdateVaccinationRequest
	// existing — текущие настройки дополнительных напоминаний
	// (заблокированные).
	existing []models.ReminderPlanDB
	// effectiveNextDate — итоговая next_date; oldNextDate — сохранённая.
	effectiveNextDate sql.NullTime
	oldNextDate       sql.NullTime
	nextChanged       bool
	// shift — сдвинуть дополнительные напоминания вместе с next_date.
	shift bool
	// hasMain/mainTime — напоминание на следующую дату существует после
	// операции и его время суток 'HH:MM'.
	hasMain  bool
	mainTime string
	rename   bool
	name     string
	loc      *time.Location
	tz       string
	now      time.Time
}

// syncVaccinationExtraReminders приводит дополнительные напоминания в
// соответствие с PATCH (см. «Вакцинации — Backend», «Редактирование»):
//
//   - итоговой next_date нет — все существующие жёстко удаляются, непустой
//     extra_reminders — 400;
//   - extra_reminders передан — это полный итоговый набор: элемент с plan_id
//     обновляется на месте (переносится, если изменился момент), без plan_id —
//     создаётся, отсутствующие жёстко удаляются;
//   - shift_extra_reminders — каждое существующее переносится на столько же
//     календарных дней, на сколько сдвинулась next_date; чей новый момент не
//     строго в будущем — удаляется;
//   - иначе существующие не меняются, но при изменении next_date проверяется,
//     что ни одно не оказалось позже неё.
//
// Остающимся напоминаниям пересчитывается value (name и vaccination_date), когда
// изменилось имя либо next_date. Возвращает ключи объектов S3 без ссылок.
func syncVaccinationExtraReminders(exec database.Executor, in vaccinationExtraSyncInput) ([]string, error) {
	deleteIDs := func(plans []models.ReminderPlanDB) ([]string, error) {
		ids := make([]uuid.UUID, 0, len(plans))
		for _, p := range plans {
			ids = append(ids, p.ID)
		}
		return database.DeleteReminderPlansWith(exec, ids)
	}

	if !in.effectiveNextDate.Valid {
		if in.req.ExtraReminders != nil && len(*in.req.ExtraReminders) > 0 {
			return nil, vaccinationBadRequest("Дополнительные напоминания допускаются только при заданной next_date")
		}
		return deleteIDs(in.existing)
	}
	nextDate := in.effectiveNextDate.Time
	var mainMoment *time.Time
	if in.hasMain {
		moment := localMoment(nextDate, in.mainTime, in.loc)
		mainMoment = &moment
	}

	existingByID := make(map[uuid.UUID]models.ReminderPlanDB, len(in.existing))
	for _, p := range in.existing {
		existingByID[p.ID] = p
	}

	type scheduledPlan struct {
		plan models.ReminderPlanDB
		date time.Time
		time string
	}
	var keep []models.ReminderPlanDB // остаются без переноса
	var moved []scheduledPlan        // переносятся на новый момент
	var created []models.VaccinationExtraReminderRequest
	var finals []vaccinationExtraMoment
	remaining := make(map[uuid.UUID]models.ReminderPlanDB, len(in.existing))
	for id, p := range existingByID {
		remaining[id] = p
	}
	var expired []models.ReminderPlanDB // удаляются при сдвиге

	switch {
	case in.req.ExtraReminders != nil:
		for _, item := range *in.req.ExtraReminders {
			date, _ := parseDateOnly(item.Date)
			timeOfDay := normalizeTimeOfDay(item.Time)
			moment := localMoment(date, timeOfDay, in.loc)
			if item.PlanID == nil || *item.PlanID == "" {
				created = append(created, item)
				finals = append(finals, vaccinationExtraMoment{date: date, moment: moment, fresh: true})
				continue
			}
			planID, _ := uuid.Parse(*item.PlanID)
			plan, ok := remaining[planID]
			if !ok {
				return nil, vaccinationBadRequest("plan_id не относится к дополнительным напоминаниям этой вакцинации")
			}
			delete(remaining, planID)
			if extraPlanMatches(plan, date, timeOfDay) {
				keep = append(keep, plan)
				finals = append(finals, vaccinationExtraMoment{date: date, moment: moment})
				continue
			}
			moved = append(moved, scheduledPlan{plan: plan, date: date, time: timeOfDay})
			finals = append(finals, vaccinationExtraMoment{date: date, moment: moment, fresh: true})
		}
	case in.shift && in.nextChanged && in.oldNextDate.Valid:
		days := int(nextDate.Sub(in.oldNextDate.Time).Hours() / 24)
		for _, p := range in.existing {
			timeOfDay := extraPlanTimeOfDay(p)
			date := p.StartDate.AddDate(0, 0, days)
			moment := localMoment(date, timeOfDay, in.loc)
			if !moment.After(in.now) {
				expired = append(expired, p)
				continue
			}
			moved = append(moved, scheduledPlan{plan: p, date: date, time: timeOfDay})
			finals = append(finals, vaccinationExtraMoment{date: date, moment: moment, fresh: true})
		}
		remaining = map[uuid.UUID]models.ReminderPlanDB{}
	default:
		for _, p := range in.existing {
			keep = append(keep, p)
			finals = append(finals, vaccinationExtraMoment{date: p.StartDate, moment: localMoment(p.StartDate, extraPlanTimeOfDay(p), in.loc)})
		}
		remaining = map[uuid.UUID]models.ReminderPlanDB{}
	}

	if err := validateVaccinationExtraMoments(finals, nextDate, mainMoment, in.nextChanged, in.now); err != nil {
		return nil, err
	}

	var orphanKeys []string
	gone := expired
	for _, p := range in.existing {
		if _, ok := remaining[p.ID]; ok {
			gone = append(gone, p)
		}
	}
	if len(gone) > 0 {
		keys, err := deleteIDs(gone)
		if err != nil {
			return nil, err
		}
		orphanKeys = append(orphanKeys, keys...)
	}
	for _, m := range moved {
		timeOfDay := m.time
		keys, err := rescheduleVaccinationReminderPlan(exec, m.plan, m.date, timeOfDay, in.loc, in.tz, in.now)
		if err != nil {
			return nil, err
		}
		orphanKeys = append(orphanKeys, keys...)
	}
	if in.rename || in.nextChanged {
		value, err := vaccinationEventValue(in.name, &nextDate)
		if err != nil {
			return nil, err
		}
		updated := make([]models.ReminderPlanDB, 0, len(keep)+len(moved))
		updated = append(updated, keep...)
		for _, m := range moved {
			updated = append(updated, m.plan)
		}
		for _, p := range updated {
			if err := database.UpdateReminderPlanWith(exec, p.ID, database.ReminderPlanUpdate{Value: &value}); err != nil {
				return nil, err
			}
		}
	}
	if err := createVaccinationExtraReminders(exec, in.userID, in.vaccination.PetID, in.vaccination.ID, created, in.loc, in.tz, in.name, nextDate, in.now); err != nil {
		return nil, err
	}
	return orphanKeys, nil
}

// groupVaccinationExtraReminders строит ответы дополнительных напоминаний по
// прививкам: по возрастанию момента, момент — в часовом поясе настроек (дата и
// время суток настроек разового расписания).
func groupVaccinationExtraReminders(plans []models.ReminderPlanDB) map[uuid.UUID][]models.VaccinationExtraReminderResponse {
	result := make(map[uuid.UUID][]models.VaccinationExtraReminderResponse)
	for _, p := range plans {
		if !p.SourceID.Valid {
			continue
		}
		result[p.SourceID.UUID] = append(result[p.SourceID.UUID], models.VaccinationExtraReminderResponse{
			PlanID: p.ID.String(),
			Date:   p.StartDate.Format("2006-01-02"),
			Time:   extraPlanTimeOfDay(p)[:5],
		})
	}
	for _, items := range result {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].Date != items[j].Date {
				return items[i].Date < items[j].Date
			}
			return items[i].Time < items[j].Time
		})
	}
	return result
}

// deleteVaccinationExtraRemindersWith жёстко удаляет все дополнительные
// напоминания прививки вместе с их напоминаниями и файлами. Возвращает ключи
// объектов S3 без ссылок.
func deleteVaccinationExtraRemindersWith(exec database.Executor, vaccinationID uuid.UUID) ([]string, error) {
	extras, err := database.ListVaccinationExtraPlansWith(exec, []uuid.UUID{vaccinationID}, true)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(extras))
	for _, p := range extras {
		ids = append(ids, p.ID)
	}
	return database.DeleteReminderPlansWith(exec, ids)
}

// applyScheduleToVaccination применяет новое разовое расписание настроек
// вакцинации (PATCH /reminder-plans/{id}, «Изменить все») к её записи и
// проверяет инвариант «дата дополнительного напоминания не позже next_date»:
//
//   - напоминание на следующую вакцинацию (source = vaccination) —
//     дата записывается в next_date (время суток остаётся в настройках);
//     перенос на дату раньше любого дополнительного напоминания либо на его
//     момент — 400;
//   - дополнительное напоминание (source = vaccination_extra) — поля вакцинации не меняются; перенос на дату позже
//     next_date либо на момент другого напоминания вакцинации — 400.
//
// Моменты трактуются как местное время пояса loc запроса.
func applyScheduleToVaccination(tx *sql.Tx, plan models.ReminderPlanDB, spec reminderScheduleSpec, loc *time.Location) error {
	vaccination, err := database.GetVaccinationByIDWith(tx, plan.SourceID.UUID, true)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	timeOfDay := "00:00"
	if len(spec.Times) > 0 {
		timeOfDay = normalizeTimeOfDay(spec.Times[0].Time)
	}
	newMoment := localMoment(spec.StartDate, timeOfDay, loc)

	extras, err := database.ListVaccinationExtraPlansWith(tx, []uuid.UUID{vaccination.ID}, false)
	if err != nil {
		return err
	}

	isMain := plan.Source == models.ReminderSourceVaccination
	if isMain {
		for _, extra := range extras {
			if extra.StartDate.After(spec.StartDate) {
				return vaccinationBadRequest("Дата напоминания на следующую вакцинацию не может быть раньше дат дополнительных напоминаний")
			}
			if localMoment(extra.StartDate, extraPlanTimeOfDay(extra), loc).Equal(newMoment) {
				return vaccinationBadRequest("Моменты напоминаний вакцинации не должны совпадать")
			}
		}
		if err := refreshVaccinationExtraDates(tx, vaccination, extras, spec.StartDate); err != nil {
			return err
		}
		return database.SetVaccinationNextDateWith(tx, vaccination.ID, spec.StartDate)
	}

	if vaccination.NextDate.Valid {
		if spec.StartDate.After(vaccination.NextDate.Time) {
			return vaccinationBadRequest("Дата дополнительного напоминания не может быть позже даты следующей вакцинации")
		}
		if vaccination.NextPlanID.Valid && vaccination.NextReminderTime.Valid {
			mainMoment := localMoment(vaccination.NextDate.Time, normalizeTimeOfDay(vaccination.NextReminderTime.String), loc)
			if newMoment.Equal(mainMoment) {
				return vaccinationBadRequest("Моменты напоминаний вакцинации не должны совпадать")
			}
		}
	}
	for _, extra := range extras {
		if extra.ID == plan.ID {
			continue
		}
		if localMoment(extra.StartDate, extraPlanTimeOfDay(extra), loc).Equal(newMoment) {
			return vaccinationBadRequest("Моменты напоминаний вакцинации не должны совпадать")
		}
	}
	return nil
}

// vaccinationCompletion — завершение вакцинации отметкой «выполнено»
// напоминания на следующую вакцинацию.
type vaccinationCompletion struct {
	vaccinationID uuid.UUID
	extraPlanIDs  []uuid.UUID
}

// findVaccinationCompletion возвращает завершение вакцинации, если plan —
// напоминание на следующую вакцинацию (source = vaccination); для остальных
// настроек (в том числе дополнительного напоминания вакцинации, source =
// vaccination_extra, поля которой при отметке не меняются) возвращает nil. Вызывается до
// закрытия напоминания: вместе с опустевшими настройками ссылка next_plan_id
// обнуляется.
func findVaccinationCompletion(tx *sql.Tx, plan models.ReminderPlanDB) (*vaccinationCompletion, error) {
	if plan.Source != models.ReminderSourceVaccination || !plan.SourceID.Valid {
		return nil, nil
	}
	vaccination, err := database.GetVaccinationByIDWith(tx, plan.SourceID.UUID, true)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	extras, err := database.ListVaccinationExtraPlansWith(tx, []uuid.UUID{vaccination.ID}, true)
	if err != nil {
		return nil, err
	}
	completion := &vaccinationCompletion{vaccinationID: vaccination.ID}
	for _, extra := range extras {
		completion.extraPlanIDs = append(completion.extraPlanIDs, extra.ID)
	}
	return completion, nil
}

// apply очищает next_date вакцинации, записывает completed_at и completed_on
// (дату фактического выполнения) и жёстко удаляет её дополнительные
// напоминания. Возвращает ключи объектов S3 без ссылок.
func (c *vaccinationCompletion) apply(tx *sql.Tx, now time.Time, completedOn time.Time) ([]string, error) {
	if err := database.CompleteVaccinationWith(tx, c.vaccinationID, now, completedOn); err != nil {
		return nil, err
	}
	return database.DeleteReminderPlansWith(tx, c.extraPlanIDs)
}

// refreshVaccinationExtraDates пересчитывает value.vaccination_date у
// дополнительных напоминаний по итоговой next_date, если она изменилась
// относительно сохранённой в вакцинации (перенос напоминания на следующую
// вакцинацию из календаря). Расписание самих дополнительных напоминаний не
// меняется.
func refreshVaccinationExtraDates(exec database.Executor, vaccination *models.VaccinationDB, extras []models.ReminderPlanDB, nextDate time.Time) error {
	if len(extras) == 0 {
		return nil
	}
	if vaccination.NextDate.Valid && vaccination.NextDate.Time.Format("2006-01-02") == nextDate.Format("2006-01-02") {
		return nil
	}
	value, err := vaccinationEventValue(vaccination.Name, &nextDate)
	if err != nil {
		return err
	}
	for _, extra := range extras {
		if err := database.UpdateReminderPlanWith(exec, extra.ID, database.ReminderPlanUpdate{Value: &value}); err != nil {
			return err
		}
	}
	return nil
}
