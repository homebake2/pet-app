package handlers

import (
	"database/sql"
	"myauthservice/database"
	"myauthservice/models"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustParseDate(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	require.NoError(t, err)
	return d
}

func boolPtr(b bool) *bool { return &b }

func intPtr(v int) *int { return &v }

// testMedication — лекарство с расписанием из stages начиная с start.
func testMedication(t *testing.T, start, end string, stages []models.MedicationStage) models.MedicationDB {
	t.Helper()
	m := models.MedicationDB{MedicationSchedule: models.MedicationSchedule{
		StartDate: sql.NullTime{Time: mustParseDate(t, start), Valid: true},
		Stages:    stages,
	}}
	if end != "" {
		m.EndDate = sql.NullTime{Time: mustParseDate(t, end), Valid: true}
	}
	return m
}

func moments(list []models.ReminderMoment) []string {
	result := make([]string, 0, len(list))
	for _, m := range list {
		s := m.RemindAt.UTC().Format("2006-01-02T15:04Z")
		if m.Notes != nil {
			s += " " + *m.Notes
		}
		result = append(result, s)
	}
	return result
}

// «5 дней по 2, затем по 1, затем по ½ через день»: этапы идут подряд, интервал
// every_n_days отсчитывается от первого дня своего этапа, доза времени
// становится заметкой напоминания.
func TestMedicationMoments_Stages(t *testing.T) {
	two, one, half := "2 таблетки", "1 таблетка", "½ таблетки"
	m := testMedication(t, "2098-01-01", "2098-01-12", []models.MedicationStage{
		{FrequencyType: "daily", DurationDays: intPtr(3), Times: []models.MedicationTimeSlot{{Time: "09:00", DoseNote: &two}}},
		{FrequencyType: "daily", DurationDays: intPtr(2), Times: []models.MedicationTimeSlot{{Time: "09:00", DoseNote: &one}}},
		{FrequencyType: "every_n_days", IntervalDays: intPtr(3), Times: []models.MedicationTimeSlot{{Time: "09:00", DoseNote: &half}}},
	})

	got := medicationMoments(m.MedicationSchedule, time.UTC, mustRFC3339("2097-12-01T00:00:00Z"), nil, 60)

	assert.Equal(t, []string{
		"2098-01-01T09:00Z 2 таблетки",
		"2098-01-02T09:00Z 2 таблетки",
		"2098-01-03T09:00Z 2 таблетки",
		"2098-01-04T09:00Z 1 таблетка",
		"2098-01-05T09:00Z 1 таблетка",
		"2098-01-06T09:00Z ½ таблетки",
		"2098-01-09T09:00Z ½ таблетки",
		"2098-01-12T09:00Z ½ таблетки",
	}, moments(got))
}

// Дни недели этапа, потолок и пропуск закрытых моментов считаются по всем
// этапам сразу.
func TestMedicationMoments_LimitClosedAndWeekdays(t *testing.T) {
	m := testMedication(t, "2098-01-01", "", []models.MedicationStage{
		{FrequencyType: "daily", DurationDays: intPtr(2), Times: []models.MedicationTimeSlot{{Time: "20:00"}, {Time: "08:00"}}},
		{FrequencyType: "specific_days", Weekdays: []int{1}, Times: []models.MedicationTimeSlot{{Time: "10:00"}}},
	})
	after := mustRFC3339("2097-12-01T00:00:00Z")
	closed := map[int64]bool{mustRFC3339("2098-01-01T20:00:00Z").Unix(): true}

	got := medicationMoments(m.MedicationSchedule, time.UTC, after, closed, 5)

	// 2098-01-06 — понедельник.
	assert.Equal(t, []string{
		"2098-01-01T08:00Z",
		"2098-01-02T08:00Z",
		"2098-01-02T20:00Z",
		"2098-01-06T10:00Z",
		"2098-01-13T10:00Z",
	}, moments(got))
	assert.Empty(t, medicationMoments(m.MedicationSchedule, time.UTC, after, nil, 0))
}

// Курс по дням недели, начатый годы назад без даты окончания, по-прежнему даёт
// моменты.
func TestMedicationMoments_OldSpecificDaysCourse(t *testing.T) {
	m := testMedication(t, "2020-01-01", "", []models.MedicationStage{
		{FrequencyType: "specific_days", Weekdays: []int{3}, Times: []models.MedicationTimeSlot{{Time: "10:00"}}},
	})

	got := medicationMoments(m.MedicationSchedule, time.UTC, mustRFC3339("2026-11-26T00:00:00Z"), nil, 2)

	assert.Equal(t, []string{"2026-12-02T10:00Z", "2026-12-09T10:00Z"}, moments(got))
}

func TestCurrentMedicationWindow(t *testing.T) {
	m := testMedication(t, "2024-06-10", "2024-06-20", []models.MedicationStage{
		{FrequencyType: "daily", DurationDays: intPtr(3), Times: []models.MedicationTimeSlot{{Time: "08:00"}}},
		{FrequencyType: "every_n_days", IntervalDays: intPtr(2), Times: []models.MedicationTimeSlot{{Time: "09:00"}}},
	})
	cases := map[string]string{
		"2024-06-01": "2024-06-10", // до начала — первый
		"2024-06-12": "2024-06-10",
		"2024-06-13": "2024-06-13",
		"2024-07-01": "2024-06-13", // после конца — последний
	}
	for today, start := range cases {
		w, ok := currentMedicationWindow(m.MedicationSchedule, mustParseDate(t, today))
		require.True(t, ok)
		assert.Equal(t, start, w.start.Format("2006-01-02"), today)
	}
	_, ok := currentMedicationWindow(models.MedicationSchedule{AsNeeded: true}, mustParseDate(t, "2024-06-01"))
	assert.False(t, ok)
}

func TestMedicationNextDose(t *testing.T) {
	daily := func(start, end string, times ...string) models.MedicationDB {
		return testMedication(t, start, end, dailyStages(times...))
	}
	format := func(at *time.Time) string {
		if at == nil {
			return ""
		}
		return at.UTC().Format(time.RFC3339)
	}
	moscow, err := time.LoadLocation("Europe/Moscow")
	require.NoError(t, err)
	bogota, err := time.LoadLocation("America/Bogota")
	require.NoError(t, err)

	cases := []struct {
		name string
		m    models.MedicationDB
		now  string
		loc  *time.Location
		want string
	}{
		{"по необходимости", models.MedicationDB{MedicationSchedule: models.MedicationSchedule{AsNeeded: true}}, "2024-06-01T00:00:00Z", time.UTC, ""},
		{"старт впереди", daily("2024-06-10", "", "08:00", "20:00"), "2024-06-01T00:00:00Z", time.UTC, "2024-06-10T08:00:00Z"},
		{"момент ровно сейчас", daily("2024-01-01", "", "10:00"), "2024-06-15T10:00:00Z", time.UTC, "2024-06-15T10:00:00Z"},
		{"позднее сегодня", daily("2024-01-01", "", "08:00", "20:00"), "2024-06-15T10:00:00Z", time.UTC, "2024-06-15T20:00:00Z"},
		{"завтра", daily("2024-01-01", "", "08:00", "20:00"), "2024-06-15T23:00:00Z", time.UTC, "2024-06-16T08:00:00Z"},
		{"курс прошёл", daily("2024-01-01", "2024-01-31", "08:00"), "2024-06-15T00:00:00Z", time.UTC, ""},
		{"местное время", daily("2024-01-01", "", "08:00", "12:00", "20:00"), "2024-06-15T10:00:00Z", moscow, "2024-06-15T17:00:00Z"},
		{"местное сегодня позже UTC", daily("2024-01-01", "", "08:00"), "2024-06-14T22:30:00Z", moscow, "2024-06-15T05:00:00Z"},
		{"конец курса по местной дате", daily("2024-06-01", "2024-06-14", "22:00"), "2024-06-15T02:00:00Z", bogota, "2024-06-15T03:00:00Z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, format(medicationNextDose(c.m, c.loc, mustRFC3339(c.now), nil)))
		})
	}

	finished := daily("2024-01-01", "", "08:00")
	finished.FinishedOn = sql.NullTime{Time: mustParseDate(t, "2024-06-14"), Valid: true}
	assert.Nil(t, medicationNextDose(finished, time.UTC, mustRFC3339("2024-06-15T00:00:00Z"), nil))

	// Досрочно отмеченный приём следующим не считается.
	twice := daily("2024-01-01", "", "08:00", "20:00")
	marked := map[int64]bool{mustRFC3339("2024-06-15T20:00:00Z").Unix(): true}
	assert.Equal(t, "2024-06-16T08:00:00Z",
		format(medicationNextDose(twice, time.UTC, mustRFC3339("2024-06-15T10:00:00Z"), marked)))
}

func TestReminderMarkable(t *testing.T) {
	moscow, ok := loadTimeZone("Europe/Moscow")
	require.True(t, ok)
	now := mustRFC3339("2024-06-15T10:00:00Z")
	laterToday := mustRFC3339("2024-06-15T18:00:00Z")

	assert.True(t, reminderMarkable(models.ReminderSourceVaccination, now.Add(-time.Hour), time.UTC, now))
	assert.True(t, reminderMarkable(models.ReminderSourceManual, laterToday, time.UTC, now))
	assert.True(t, reminderMarkable(models.ReminderSourceMedication, laterToday, time.UTC, now))
	assert.False(t, reminderMarkable(models.ReminderSourceVaccination, laterToday, time.UTC, now))
	assert.False(t, reminderMarkable(models.ReminderSourceVaccinationExtra, laterToday, time.UTC, now))
	assert.False(t, reminderMarkable(models.ReminderSourceVetVisit, laterToday, time.UTC, now))
	// 22:00 UTC — уже следующий день по Москве.
	nextLocalDay := mustRFC3339("2024-06-15T22:00:00Z")
	assert.True(t, reminderMarkable(models.ReminderSourceManual, nextLocalDay, time.UTC, now))
	assert.False(t, reminderMarkable(models.ReminderSourceManual, nextLocalDay, moscow, now))
}

func TestMedicationIsCompleted(t *testing.T) {
	now := mustRFC3339("2024-06-15T12:00:00Z")
	m := testMedication(t, "2024-06-01", "2024-06-15", dailyStages("08:00"))
	assert.False(t, medicationIsCompleted(m, time.UTC, now), "последний день курса ещё не завершён")
	assert.True(t, medicationIsCompleted(m, time.UTC, now.AddDate(0, 0, 1)))
	kiritimati, err := time.LoadLocation("Pacific/Kiritimati")
	require.NoError(t, err)
	assert.True(t, medicationIsCompleted(m, kiritimati, now), "«сегодня» берётся в поясе запроса")

	m.EndDate = sql.NullTime{}
	assert.False(t, medicationIsCompleted(m, time.UTC, now))
	m.FinishedOn = sql.NullTime{Time: mustParseDate(t, "2024-06-15"), Valid: true}
	assert.True(t, medicationIsCompleted(m, time.UTC, now))
}

// can_add: ближайшие моменты позже и now, и самого позднего созданного
// напоминания, в пределах 60 будущих.
func TestMedicationAddableReminders(t *testing.T) {
	now := mustRFC3339("2098-01-01T00:00:00Z")
	open := testMedication(t, "2098-01-01", "", dailyStages("08:00"))

	assert.Len(t, medicationAddableReminders(open, database.ReminderSetStats{}, time.UTC, now), 60)

	latest := mustRFC3339("2098-02-01T08:00:00Z")
	got := medicationAddableReminders(open, database.ReminderSetStats{Remaining: 55, Latest: latest}, time.UTC, now)
	assert.Equal(t, []string{
		"2098-02-02T08:00Z", "2098-02-03T08:00Z", "2098-02-04T08:00Z", "2098-02-05T08:00Z", "2098-02-06T08:00Z",
	}, moments(got))

	assert.Empty(t, medicationAddableReminders(open, database.ReminderSetStats{Remaining: 60, Latest: latest}, time.UTC, now))

	short := testMedication(t, "2098-01-01", "2098-01-03", dailyStages("08:00"))
	assert.Len(t, medicationAddableReminders(short, database.ReminderSetStats{Remaining: 2, Latest: mustRFC3339("2098-01-02T08:00:00Z")}, time.UTC, now), 1)

	finished := open
	finished.FinishedOn = sql.NullTime{Time: mustParseDate(t, "2097-12-31"), Valid: true}
	assert.Empty(t, medicationAddableReminders(finished, database.ReminderSetStats{}, time.UTC, now))
	assert.Empty(t, medicationAddableReminders(models.MedicationDB{MedicationSchedule: models.MedicationSchedule{AsNeeded: true}}, database.ReminderSetStats{}, time.UTC, now))
}

func TestMedicationRemainingAfter(t *testing.T) {
	now := mustRFC3339("2098-01-01T00:00:00Z")
	m := testMedication(t, "2098-01-01", "2098-01-20", dailyStages("08:00"))
	var open []time.Time
	for day := 1; day <= 8; day++ {
		open = append(open, mustRFC3339("2098-01-01T08:00:00Z").AddDate(0, 0, day-1))
	}
	latest := open[len(open)-1]
	after := func(index int) *int {
		return medicationRemainingAfter(m, time.UTC, latest, open, open[index], now)
	}

	assert.Nil(t, after(0), "после первого остаётся 7 — предупреждать рано")
	require.NotNil(t, after(2))
	assert.Equal(t, 5, *after(2))
	require.NotNil(t, after(7))
	assert.Equal(t, 0, *after(7))

	// Расписание не продолжается дальше созданных напоминаний.
	full := mustRFC3339("2098-01-20T08:00:00Z")
	assert.Nil(t, medicationRemainingAfter(m, time.UTC, full, open, open[7], now))
	// Курс завершён.
	finished := m
	finished.FinishedOn = sql.NullTime{Time: mustParseDate(t, "2097-12-31"), Valid: true}
	assert.Nil(t, medicationRemainingAfter(finished, time.UTC, latest, open, open[7], now))
}

func TestParseMedicationSchedule(t *testing.T) {
	stage := func(mutate func(*models.MedicationStage)) models.MedicationStage {
		s := dailyStages("08:00")[0]
		if mutate != nil {
			mutate(&s)
		}
		return s
	}
	withDuration := stage(func(s *models.MedicationStage) { s.DurationDays = intPtr(5) })
	start := strPtr("2024-01-01")
	long := string(make([]rune, 101))

	invalid := map[string]struct {
		asNeeded   bool
		start, end *string
		stages     []models.MedicationStage
	}{
		"as_needed с этапами":              {true, nil, nil, dailyStages("08:00")},
		"as_needed с датой начала":         {true, start, nil, nil},
		"as_needed с датой окончания":      {true, nil, start, nil},
		"без start_date":                   {false, nil, nil, dailyStages("08:00")},
		"без этапов":                       {false, start, nil, nil},
		"семь этапов":                      {false, start, nil, []models.MedicationStage{withDuration, withDuration, withDuration, withDuration, withDuration, withDuration, stage(nil)}},
		"once не частота этапа":            {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.FrequencyType = "once" })}},
		"as_needed не частота этапа":       {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.FrequencyType = "as_needed" })}},
		"weekdays при daily":               {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.Weekdays = []int{1} })}},
		"specific_days без дней":           {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.FrequencyType = "specific_days" })}},
		"интервал вне диапазона":           {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.FrequencyType, s.IntervalDays = "every_n_days", intPtr(400) })}},
		"без времён":                       {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.Times = nil })}},
		"пять времён":                      {false, start, nil, dailyStages("01:00", "02:00", "03:00", "04:00", "05:00")},
		"повтор времени":                   {false, start, nil, dailyStages("08:00", "08:00:00")},
		"длинная доза":                     {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.Times[0].DoseNote = &long })}},
		"длительность у последнего":        {false, start, nil, []models.MedicationStage{withDuration}},
		"нет длительности не у последнего": {false, start, nil, []models.MedicationStage{stage(nil), stage(nil)}},
		"длительность 366":                 {false, start, nil, []models.MedicationStage{stage(func(s *models.MedicationStage) { s.DurationDays = intPtr(366) }), stage(nil)}},
		"конец до последнего этапа":        {false, start, strPtr("2024-01-05"), []models.MedicationStage{withDuration, stage(nil)}},
	}
	for name, c := range invalid {
		t.Run(name, func(t *testing.T) {
			_, msg := parseMedicationSchedule(c.asNeeded, c.start, c.end, c.stages)
			assert.NotEmpty(t, msg)
		})
	}

	schedule, msg := parseMedicationSchedule(false, start, strPtr("2024-01-06"), []models.MedicationStage{
		withDuration,
		stage(func(s *models.MedicationStage) {
			s.Times = []models.MedicationTimeSlot{{Time: "09:30:00", DoseNote: strPtr("")}}
		}),
	})
	require.Empty(t, msg, "конец в первый день последнего этапа допустим")
	assert.Equal(t, "09:30", schedule.Stages[1].Times[0].Time)
	assert.Nil(t, schedule.Stages[1].Times[0].DoseNote)

	empty, msg := parseMedicationSchedule(true, nil, nil, nil)
	require.Empty(t, msg)
	assert.True(t, empty.AsNeeded)
}

func TestMergeAndCompareMedicationSchedule(t *testing.T) {
	current := testMedication(t, "2098-01-01", "2098-01-10", dailyStages("08:00", "20:00")).MedicationSchedule

	same, msg := mergeMedicationSchedule(current, models.UpdateMedicationRequest{})
	require.Empty(t, msg)
	assert.True(t, sameMedicationSchedule(current, same))

	reordered := dailyStages("20:00", "08:00:00")
	same, msg = mergeMedicationSchedule(current, models.UpdateMedicationRequest{Stages: &reordered})
	require.Empty(t, msg)
	assert.True(t, sameMedicationSchedule(current, same), "порядок времён расписание не меняет")

	cleared, msg := mergeMedicationSchedule(current, models.UpdateMedicationRequest{EndDate: models.OptionalField[string]{Set: true}})
	require.Empty(t, msg)
	assert.False(t, cleared.EndDate.Valid)
	assert.False(t, sameMedicationSchedule(current, cleared))

	asNeeded, msg := mergeMedicationSchedule(current, models.UpdateMedicationRequest{AsNeeded: boolPtr(true)})
	require.Empty(t, msg, "переход на as_needed сам убирает даты и этапы")
	assert.True(t, asNeeded.AsNeeded)
	assert.False(t, asNeeded.StartDate.Valid)

	_, msg = mergeMedicationSchedule(asNeeded, models.UpdateMedicationRequest{AsNeeded: boolPtr(false)})
	assert.NotEmpty(t, msg, "возврат к расписанию требует start_date и stages")
}
