// Напоминания визита — настройки напоминания с source = vet_visit,
// type = vet_visit, разовое расписание, по одному напоминанию в каждых. До
// трёх на визит; момент строго в будущем и не позже момента визита.
package handlers

import (
	"database/sql"
	"encoding/json"
	"myauthservice/database"
	"myauthservice/models"
	"myauthservice/openapi"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// visitMoment — дата и необязательное местное время визита.
type visitMoment struct {
	date time.Time
	// timeOfDay — 'HH:MM'; не задано, если время не указано.
	timeOfDay sql.NullString
}

func visitMomentOf(v models.VetVisitDB) visitMoment {
	return visitMoment{date: dateOnlyUTC(v.VisitDate), timeOfDay: v.VisitTime}
}

func (m visitMoment) equal(other visitMoment) bool {
	return m.date.Equal(other.date) && m.timeOfDay == other.timeOfDay
}

// reached сообщает, наступил ли момент визита в поясе loc. Визит без времени на
// сегодня и раньше считается наступившим.
func (m visitMoment) reached(loc *time.Location, now time.Time) bool {
	if m.timeOfDay.Valid {
		return !localMoment(m.date, m.timeOfDay.String, loc).After(now)
	}
	return !m.date.After(calendarDateOf(now, loc))
}

// allowsReminder сообщает, что момент напоминания не позже момента визита (без
// времени визита — не позже конца дня визита).
func (m visitMoment) allowsReminder(at time.Time, loc *time.Location) bool {
	if m.timeOfDay.Valid {
		return !at.After(localMoment(m.date, m.timeOfDay.String, loc))
	}
	return at.Before(localMoment(m.date.AddDate(0, 0, 1), "00:00", loc))
}

// orderKey упорядочивает визиты по моменту; визит без времени для сравнения —
// конец своего дня.
func (m visitMoment) orderKey() string {
	timeOfDay := "24:00"
	if m.timeOfDay.Valid {
		timeOfDay = m.timeOfDay.String
	}
	return m.date.Format("2006-01-02") + "T" + timeOfDay
}

// visitReminder — разобранный элемент reminders запроса.
type visitReminder struct {
	planID    uuid.NullUUID
	date      time.Time
	timeOfDay string
}

// parseVisitReminders проверяет формат элементов reminders: не больше трёх,
// дата YYYY-MM-DD и время HH:MM[:SS] (секунды отбрасываются), plan_id (если
// разрешён) — различные UUID.
func parseVisitReminders(items []models.VetVisitReminderInput, allowPlanID bool) ([]visitReminder, string) {
	if len(items) > models.VetVisitMaxReminders {
		return nil, "Напоминаний визита не может быть больше трёх"
	}
	result := make([]visitReminder, 0, len(items))
	seen := make(map[uuid.UUID]bool, len(items))
	for _, item := range items {
		date, err := parseDateOnly(item.Date)
		if err != nil {
			return nil, "Некорректный формат date напоминания, ожидается YYYY-MM-DD"
		}
		if !isValidTimeOfDay(item.Time) {
			return nil, "Некорректный формат time напоминания, ожидается HH:MM[:SS]"
		}
		reminder := visitReminder{date: date, timeOfDay: item.Time[:5]}
		if item.PlanID != nil && *item.PlanID != "" {
			if !allowPlanID {
				return nil, "Поле plan_id напоминания не допускается при создании"
			}
			id, err := uuid.Parse(*item.PlanID)
			if err != nil {
				return nil, "Поле plan_id напоминания должно быть UUID"
			}
			if seen[id] {
				return nil, "plan_id напоминаний не должны повторяться"
			}
			seen[id] = true
			reminder.planID = uuid.NullUUID{UUID: id, Valid: true}
		}
		result = append(result, reminder)
	}
	return result, ""
}

func visitBadRequest(msg string) error {
	return newReminderHTTPError(http.StatusBadRequest, openapi.VALIDATIONERROR, msg)
}

// vetVisitPlanValue — value настроек напоминания визита.
func vetVisitPlanValue(reason string, moment visitMoment) (json.RawMessage, error) {
	return json.Marshal(struct {
		Reason    string `json:"reason"`
		VisitDate string `json:"visit_date"`
		VisitTime string `json:"visit_time,omitempty"`
	}{Reason: reason, VisitDate: moment.date.Format("2006-01-02"), VisitTime: moment.timeOfDay.String})
}

// planDateTime возвращает дату и время суток разовых настроек.
func planDateTime(plan models.ReminderPlanDB) (time.Time, string) {
	timeOfDay := "00:00"
	if len(plan.Times) > 0 {
		timeOfDay = normalizeTimeOfDay(plan.Times[0])
	}
	return dateOnlyUTC(plan.StartDate), timeOfDay
}

func planLocation(plan models.ReminderPlanDB, fallback *time.Location) *time.Location {
	if loc, ok := loadTimeZone(plan.TZ); ok {
		return loc
	}
	return fallback
}

// freshReminderMoment строит момент создаваемого или переносимого напоминания
// и проверяет его правила.
func (w *vetVisitWriter) freshReminderMoment(visit visitMoment, item visitReminder) (time.Time, error) {
	at := localMoment(item.date, item.timeOfDay, w.loc)
	if !at.After(w.now) {
		return time.Time{}, visitBadRequest("Момент напоминания визита должен быть в будущем")
	}
	if !visit.allowsReminder(at, w.loc) {
		return time.Time{}, visitBadRequest("Напоминание не может быть позже визита")
	}
	return at, nil
}

// createReminder создаёт настройки одного напоминания визита.
func (w *vetVisitWriter) createReminder(petID, visitID uuid.UUID, reason string, visit visitMoment, item visitReminder, at time.Time) error {
	value, err := vetVisitPlanValue(reason, visit)
	if err != nil {
		return err
	}
	ownerID, err := uuid.Parse(w.userID)
	if err != nil {
		return err
	}
	plan := models.ReminderPlanDB{
		ID:            uuid.New(),
		UserID:        ownerID,
		Source:        models.ReminderSourceVetVisit,
		SourceID:      uuid.NullUUID{UUID: visitID, Valid: true},
		Type:          "vet_visit",
		Value:         value,
		FrequencyType: models.ReminderFrequencyOnce,
		Times:         []string{item.timeOfDay},
		StartDate:     item.date,
		TZ:            w.tz,
	}
	return database.InsertReminderPlanWith(w.tx, plan, []uuid.UUID{petID}, []models.ReminderMoment{{RemindAt: at.UTC()}})
}

// createReminders создаёт напоминания нового визита: моменты различны.
func (w *vetVisitWriter) createReminders(petID, visitID uuid.UUID, reason string, visit visitMoment, items []visitReminder) error {
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		at, err := w.freshReminderMoment(visit, item)
		if err != nil {
			return err
		}
		if seen[at.Unix()] {
			return visitBadRequest("Моменты напоминаний визита не должны совпадать")
		}
		seen[at.Unix()] = true
		if err := w.createReminder(petID, visitID, reason, visit, item, at); err != nil {
			return err
		}
	}
	return nil
}

// moveVisitReminder переносит настройки напоминания визита на новый момент:
// само напоминание и его файлы сохраняются.
func moveVisitReminder(exec database.Executor, planID uuid.UUID, date time.Time, timeOfDay string, at time.Time, tz string) error {
	if err := database.MoveOpenReminderWith(exec, planID, at); err != nil {
		return err
	}
	return database.UpdateReminderPlanWith(exec, planID, database.ReminderPlanUpdate{Schedule: &database.ReminderPlanSchedule{
		FrequencyType: models.ReminderFrequencyOnce,
		Times:         []string{timeOfDay},
		StartDate:     date,
		TZ:            tz,
	}})
}

func (w *vetVisitWriter) deletePlans(plans []models.ReminderPlanDB) error {
	ids := make([]uuid.UUID, 0, len(plans))
	for _, plan := range plans {
		ids = append(ids, plan.ID)
	}
	keys, err := database.DeleteReminderPlansWith(w.tx, ids)
	w.orphanKeys = append(w.orphanKeys, keys...)
	return err
}

// replaceReminders приводит напоминания визита к полному новому списку items.
// Элемент с plan_id относится к существующим настройкам; элемент без него,
// совпадающий по дате и времени с существующими, сохраняет их (повторная
// отправка запроса ничего не пересоздаёт). Не вошедшие в список удаляются.
// visitChanged требует, чтобы и сохраняемые напоминания укладывались в новый
// момент визита.
func (w *vetVisitWriter) replaceReminders(petID, visitID uuid.UUID, reason string, visit visitMoment, plans []models.ReminderPlanDB, items []visitReminder, visitChanged bool) error {
	unclaimed := make(map[uuid.UUID]models.ReminderPlanDB, len(plans))
	for _, plan := range plans {
		unclaimed[plan.ID] = plan
	}
	matches := func(plan models.ReminderPlanDB, item visitReminder) bool {
		date, timeOfDay := planDateTime(plan)
		return date.Equal(item.date) && timeOfDay == item.timeOfDay
	}

	claimed := make([]*models.ReminderPlanDB, len(items))
	for i, item := range items {
		if !item.planID.Valid {
			continue
		}
		plan, ok := unclaimed[item.planID.UUID]
		if !ok {
			return visitBadRequest("plan_id не относится к напоминаниям этого визита")
		}
		delete(unclaimed, plan.ID)
		claimed[i] = &plan
	}
	for i, item := range items {
		if item.planID.Valid {
			continue
		}
		for _, plan := range plans {
			if _, free := unclaimed[plan.ID]; free && matches(plan, item) {
				delete(unclaimed, plan.ID)
				claimed[i] = &plan
				break
			}
		}
	}

	moments := make([]time.Time, len(items))
	kept := make([]bool, len(items))
	seen := make(map[int64]bool, len(items))
	for i, item := range items {
		if plan := claimed[i]; plan != nil && matches(*plan, item) {
			kept[i] = true
			loc := planLocation(*plan, w.loc)
			moments[i] = localMoment(item.date, item.timeOfDay, loc)
			if visitChanged && !visit.allowsReminder(moments[i], loc) {
				return visitBadRequest("Напоминание не может быть позже визита")
			}
		} else {
			at, err := w.freshReminderMoment(visit, item)
			if err != nil {
				return err
			}
			moments[i] = at
		}
		if seen[moments[i].Unix()] {
			return visitBadRequest("Моменты напоминаний визита не должны совпадать")
		}
		seen[moments[i].Unix()] = true
	}

	var gone []models.ReminderPlanDB
	for _, plan := range plans {
		if _, free := unclaimed[plan.ID]; free {
			gone = append(gone, plan)
		}
	}
	if err := w.deletePlans(gone); err != nil {
		return err
	}
	for i, item := range items {
		if kept[i] {
			continue
		}
		if plan := claimed[i]; plan != nil {
			if err := moveVisitReminder(w.tx, plan.ID, item.date, item.timeOfDay, moments[i], w.tz); err != nil {
				return err
			}
			continue
		}
		if err := w.createReminder(petID, visitID, reason, visit, item, moments[i]); err != nil {
			return err
		}
	}
	return nil
}

// shiftedReminder вычисляет новые дату и время напоминания при переносе визита:
// местное время сдвигается на ту же величину, что и якорь визита (арифметика
// «настенных часов»). Якорь — дата и время визита, если время есть и до, и
// после, иначе обе стороны берутся как дата без времени.
func shiftedReminder(date time.Time, timeOfDay string, oldVisit, newVisit visitMoment) (time.Time, string) {
	wall := func(date time.Time, timeOfDay string) time.Time {
		hh, mm, ss := parseTimeOfDay(timeOfDay)
		return time.Date(date.Year(), date.Month(), date.Day(), hh, mm, ss, 0, time.UTC)
	}
	oldAnchor, newAnchor := oldVisit.date, newVisit.date
	if oldVisit.timeOfDay.Valid && newVisit.timeOfDay.Valid {
		oldAnchor = wall(oldVisit.date, oldVisit.timeOfDay.String)
		newAnchor = wall(newVisit.date, newVisit.timeOfDay.String)
	}
	moved := wall(date, timeOfDay).Add(newAnchor.Sub(oldAnchor))
	return dateOnlyUTC(moved), moved.Format("15:04")
}

// shiftReminders переносит напоминания вместе с визитом; те, чей новый момент
// не в будущем или позже визита, удаляются. Пояс — tz настроек.
func (w *vetVisitWriter) shiftReminders(oldVisit, newVisit visitMoment, plans []models.ReminderPlanDB) error {
	var gone []models.ReminderPlanDB
	for _, plan := range plans {
		loc := planLocation(plan, w.loc)
		date, timeOfDay := planDateTime(plan)
		newDate, newTime := shiftedReminder(date, timeOfDay, oldVisit, newVisit)
		at := localMoment(newDate, newTime, loc)
		if !at.After(w.now) || !newVisit.allowsReminder(at, loc) {
			gone = append(gone, plan)
			continue
		}
		if newDate.Equal(date) && newTime == timeOfDay {
			continue
		}
		if err := moveVisitReminder(w.tx, plan.ID, newDate, newTime, at, plan.TZ); err != nil {
			return err
		}
	}
	return w.deletePlans(gone)
}

// refreshReminderValues применяет причину, дату и время визита к value
// настроек его напоминаний.
func (w *vetVisitWriter) refreshReminderValues(visitID uuid.UUID, reason string, visit visitMoment) error {
	plans, err := database.ListVetVisitPlansWith(w.tx, []uuid.UUID{visitID}, true)
	if err != nil {
		return err
	}
	value, err := vetVisitPlanValue(reason, visit)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if err := database.UpdateReminderPlanWith(w.tx, plan.ID, database.ReminderPlanUpdate{Value: &value}); err != nil {
			return err
		}
	}
	return nil
}

// groupVetVisitReminders строит ответы напоминаний по визитам: дата и время —
// в поясе настроек.
func groupVetVisitReminders(plans []models.ReminderPlanDB) map[uuid.UUID][]models.VetVisitReminder {
	result := make(map[uuid.UUID][]models.VetVisitReminder)
	for _, plan := range plans {
		if !plan.SourceID.Valid {
			continue
		}
		date, timeOfDay := planDateTime(plan)
		result[plan.SourceID.UUID] = append(result[plan.SourceID.UUID], models.VetVisitReminder{
			PlanID: plan.ID.String(),
			Date:   date.Format("2006-01-02"),
			Time:   timeOfDay[:5],
		})
	}
	return result
}

// rescheduleVisitPlanFromCalendar — «Изменить все» напоминание визита: меняется
// только момент, он должен быть в будущем, не позже визита и не совпадать с
// другим напоминанием визита.
func rescheduleVisitPlanFromCalendar(tx *sql.Tx, plan models.ReminderPlanDB, spec reminderScheduleSpec, loc *time.Location, tz string, now time.Time) error {
	if !plan.SourceID.Valid {
		return sql.ErrNoRows
	}
	visit, err := database.GetVetVisitByIDWith(tx, plan.SourceID.UUID, true)
	if err != nil {
		return err
	}
	timeOfDay := spec.Times[0].Time[:5]
	at := localMoment(spec.StartDate, timeOfDay, loc)
	if !at.After(now) {
		return visitBadRequest("Момент напоминания визита должен быть в будущем")
	}
	if !visitMomentOf(*visit).allowsReminder(at, loc) {
		return visitBadRequest("Напоминание не может быть позже визита")
	}
	plans, err := database.ListVetVisitPlansWith(tx, []uuid.UUID{visit.ID}, true)
	if err != nil {
		return err
	}
	for _, other := range plans {
		date, otherTime := planDateTime(other)
		if other.ID != plan.ID && localMoment(date, otherTime, planLocation(other, loc)).Equal(at) {
			return visitBadRequest("Моменты напоминаний визита не должны совпадать")
		}
	}
	return moveVisitReminder(tx, plan.ID, spec.StartDate, timeOfDay, at, tz)
}
