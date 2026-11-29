// Расписание лекарства из этапов. Первый этап начинается в start_date, каждый
// следующий — на следующий день после окончания предыдущего; конец последнего
// задаёт end_date. Моменты этапа считает общий расчёт расписания напоминаний
// (см. reminder_schedule.go): интервал every_n_days отсчитывается от первого
// дня своего этапа.
package handlers

import (
	"myauthservice/models"
	"time"
	"unicode/utf8"
)

// isoWeekday возвращает ISO-номер дня недели (пн=1..вс=7) — Go's time.Weekday
// нумерует вс=0..сб=6.
func isoWeekday(d time.Time) int {
	wd := int(d.Weekday())
	if wd == 0 {
		return 7
	}
	return wd
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// calendarDateOf возвращает календарную дату момента t в поясе loc как полночь
// UTC — тот же вид, что у дат, разобранных из YYYY-MM-DD.
func calendarDateOf(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

// dateOnlyUTC приводит календарную дату из БД к полуночи UTC.
func dateOnlyUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// medicationWindow — этап расписания вместе с его календарными границами.
type medicationWindow struct {
	stage models.MedicationStage
	start time.Time
	// end — последний день этапа; nil — без даты окончания (только у
	// последнего).
	end *time.Time
}

// medicationWindows раскладывает расписание по календарю. У лекарства «по
// необходимости» этапов нет.
func medicationWindows(s models.MedicationSchedule) []medicationWindow {
	if s.AsNeeded || !s.StartDate.Valid {
		return nil
	}
	windows := make([]medicationWindow, 0, len(s.Stages))
	start := dateOnlyUTC(s.StartDate.Time)
	for i, stage := range s.Stages {
		window := medicationWindow{stage: stage, start: start}
		if i < len(s.Stages)-1 && stage.DurationDays != nil {
			end := start.AddDate(0, 0, *stage.DurationDays-1)
			window.end = &end
			start = end.AddDate(0, 0, 1)
		} else if s.EndDate.Valid {
			end := dateOnlyUTC(s.EndDate.Time)
			window.end = &end
		}
		windows = append(windows, window)
	}
	return windows
}

// spec — расписание напоминаний этапа: слоты несут дозу по времени приёма как
// собственную заметку напоминания.
func (w medicationWindow) spec() reminderScheduleSpec {
	spec := reminderScheduleSpec{
		FrequencyType: w.stage.FrequencyType,
		Weekdays:      w.stage.Weekdays,
		StartDate:     w.start,
		EndDate:       w.end,
	}
	if w.stage.IntervalDays != nil {
		spec.IntervalDays = *w.stage.IntervalDays
	}
	for _, t := range w.stage.Times {
		slot := reminderTimeSlot{Time: normalizeTimeOfDay(t.Time)}
		if t.DoseNote != nil && *t.DoseNote != "" {
			note := *t.DoseNote
			slot.Notes = &note
		}
		spec.Times = append(spec.Times, slot)
	}
	return spec
}

// currentMedicationWindow возвращает действующий этап: содержащий today, до
// начала курса — первый, после конца — последний. ok=false без расписания.
func currentMedicationWindow(s models.MedicationSchedule, today time.Time) (medicationWindow, bool) {
	windows := medicationWindows(s)
	if len(windows) == 0 {
		return medicationWindow{}, false
	}
	for _, w := range windows {
		if w.end == nil || !today.After(*w.end) {
			return w, true
		}
	}
	return windows[len(windows)-1], true
}

// medicationMoments возвращает не более limit ближайших моментов расписания
// строго позже after по всем этапам, пропуская моменты closed.
func medicationMoments(s models.MedicationSchedule, loc *time.Location, after time.Time, closed map[int64]bool, limit int) []models.ReminderMoment {
	var moments []models.ReminderMoment
	for _, w := range medicationWindows(s) {
		if len(moments) >= limit {
			break
		}
		moments = append(moments, computeReminderMoments(w.spec(), loc, after, closed, limit-len(moments))...)
	}
	return moments
}

// medicationIsCompleted: приём завершён пользователем либо end_date раньше
// сегодняшней даты в поясе loc.
func medicationIsCompleted(m models.MedicationDB, loc *time.Location, now time.Time) bool {
	if m.FinishedOn.Valid {
		return true
	}
	return m.EndDate.Valid && dateOnlyUTC(m.EndDate.Time).Before(calendarDateOf(now, loc))
}

// medicationNextDose — ближайший момент расписания не раньше now независимо от
// набора напоминаний, кроме уже отмеченных моментов marked (приём могли
// отметить досрочно); nil у «по необходимости», завершённого курса и без
// будущих моментов.
func medicationNextDose(m models.MedicationDB, loc *time.Location, now time.Time, marked map[int64]bool) *time.Time {
	if medicationIsCompleted(m, loc, now) {
		return nil
	}
	// Моменты расписания кратны секунде, поэтому «не раньше now» — это
	// «строго позже now без одной наносекунды».
	moments := medicationMoments(m.MedicationSchedule, loc, now.Add(-time.Nanosecond), marked, 1)
	if len(moments) == 0 {
		return nil
	}
	return &moments[0].RemindAt
}

// parseMedicationSchedule проверяет схему приёма и приводит её к хранимому
// виду. Непустая строка — текст ответа 400.
func parseMedicationSchedule(asNeeded bool, startDate, endDate *string, stages []models.MedicationStage) (models.MedicationSchedule, string) {
	var schedule models.MedicationSchedule
	hasStart := startDate != nil && *startDate != ""
	hasEnd := endDate != nil && *endDate != ""

	if asNeeded {
		if hasStart || hasEnd || len(stages) > 0 {
			return schedule, "Поля start_date, end_date и stages недопустимы при as_needed=true"
		}
		schedule.AsNeeded = true
		return schedule, ""
	}

	if !hasStart {
		return schedule, "Поле start_date обязательно при as_needed=false"
	}
	start, err := parseDateOnly(*startDate)
	if err != nil {
		return schedule, "Некорректный формат start_date, ожидается YYYY-MM-DD"
	}
	if len(stages) < 1 || len(stages) > models.MedicationMaxStages {
		return schedule, "Поле stages должно содержать от 1 до 6 этапов"
	}

	lastStart := start
	normalized := make([]models.MedicationStage, 0, len(stages))
	for i, stage := range stages {
		parsed, msg := parseMedicationStage(stage, i == len(stages)-1)
		if msg != "" {
			return schedule, msg
		}
		normalized = append(normalized, parsed)
		if parsed.DurationDays != nil {
			lastStart = lastStart.AddDate(0, 0, *parsed.DurationDays)
		}
	}

	schedule.StartDate.Time, schedule.StartDate.Valid = start, true
	schedule.Stages = normalized
	if hasEnd {
		end, err := parseDateOnly(*endDate)
		if err != nil {
			return schedule, "Некорректный формат end_date, ожидается YYYY-MM-DD"
		}
		if end.Before(lastStart) {
			return schedule, "Поле end_date не может быть раньше начала последнего этапа"
		}
		schedule.EndDate.Time, schedule.EndDate.Valid = end, true
	}
	return schedule, ""
}

// parseMedicationStage проверяет этап: частота, согласованные с ней поля и
// времена — по правилам расписания напоминаний (кроме разового), длительность —
// у всех этапов, кроме последнего.
func parseMedicationStage(stage models.MedicationStage, last bool) (models.MedicationStage, string) {
	if stage.FrequencyType == models.ReminderFrequencyOnce {
		return stage, "Некорректное значение frequency_type этапа"
	}
	times := make([]string, 0, len(stage.Times))
	for _, t := range stage.Times {
		times = append(times, t.Time)
	}
	spec, msg := parseReminderSchedule(reminderScheduleInput{
		FrequencyType: stage.FrequencyType,
		Weekdays:      stage.Weekdays,
		IntervalDays:  stage.IntervalDays,
		Times:         times,
		// Дата начала этапа вычисляется из расписания, здесь она не проверяется.
		StartDate: "2000-01-01",
	})
	if msg != "" {
		return stage, msg
	}

	if last && stage.DurationDays != nil {
		return stage, "Поле duration_days не задаётся у последнего этапа"
	}
	if !last && (stage.DurationDays == nil || *stage.DurationDays < 1 || *stage.DurationDays > models.MedicationMaxStageDays) {
		return stage, "Поле duration_days обязательно и должно быть в диапазоне 1-365 у всех этапов, кроме последнего"
	}

	result := models.MedicationStage{
		FrequencyType: stage.FrequencyType,
		Weekdays:      spec.Weekdays,
		IntervalDays:  stage.IntervalDays,
		DurationDays:  stage.DurationDays,
		Times:         make([]models.MedicationTimeSlot, 0, len(stage.Times)),
	}
	for i, slot := range spec.Times {
		timeSlot := models.MedicationTimeSlot{Time: slot.Time}
		if note := stage.Times[i].DoseNote; note != nil && *note != "" {
			if utf8.RuneCountInString(*note) > models.MedicationDoseNoteMaxLen {
				return stage, "Поле dose_note превышает допустимую длину"
			}
			timeSlot.DoseNote = note
		}
		result.Times = append(result.Times, timeSlot)
	}
	return result, ""
}
