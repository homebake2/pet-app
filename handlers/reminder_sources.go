// Поведение напоминаний, зависящее от записи-источника: отметка напоминания
// визита и «напоминания заканчиваются» у лекарства.
package handlers

import (
	"database/sql"
	"errors"
	"myauthservice/database"
	"myauthservice/models"
	"time"

	"github.com/google/uuid"
)

// completeVisitReminder закрывает прошедшее напоминание визита. «Выполнено»,
// когда момент визита уже наступил и он ещё не отмечен, отмечает визит
// состоявшимся (все напоминания визита удаляются) и возвращает id факта визита.
// Иначе напоминание только закрывается без факта.
func completeVisitReminder(tx *sql.Tx, userID string, full *database.ReminderFull, done bool, now time.Time) (uuid.NullUUID, []string, error) {
	reason := models.ReminderCloseSkipped
	if done {
		reason = models.ReminderCloseDone
		if full.Plan.SourceID.Valid {
			visit, err := database.GetVetVisitByIDWith(tx, full.Plan.SourceID.UUID, true)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return uuid.NullUUID{}, nil, err
			}
			loc := planLocation(full.Plan, time.UTC)
			if visit != nil && !visit.CompletedAt.Valid && visitMomentOf(*visit).reached(loc, now) {
				writer := &vetVisitWriter{tx: tx, userID: userID, loc: loc, tz: full.Plan.TZ, now: now}
				eventID, err := writer.complete(*visit)
				if err != nil {
					return uuid.NullUUID{}, nil, err
				}
				return uuid.NullUUID{UUID: eventID, Valid: true}, writer.orphanKeys, nil
			}
		}
	}
	orphanKeys, _, err := database.CloseReminderWith(tx, full.Reminder, reason, uuid.NullUUID{}, now)
	return uuid.NullUUID{}, orphanKeys, err
}

// remainingAfterThreshold — при каком остатке набора лекарства напоминание
// сообщает, что напоминания заканчиваются.
const remainingAfterThreshold = 5

// medicationRemainingAfter возвращает remaining_after напоминания момента
// remindAt: число незавершённых напоминаний набора позже него, если расписание
// лекарства продолжается дальше самого позднего созданного напоминания, курс не
// завершён и остаток не больше порога. nil — предупреждать не о чем.
func medicationRemainingAfter(medication models.MedicationDB, loc *time.Location, latest time.Time, open []time.Time, remindAt, now time.Time) *int {
	if medicationIsCompleted(medication, loc, now) {
		return nil
	}
	if len(medicationMoments(medication.MedicationSchedule, loc, latest, nil, 1)) == 0 {
		return nil
	}
	remaining := 0
	for _, at := range open {
		if at.After(remindAt) {
			remaining++
		}
	}
	if remaining > remainingAfterThreshold {
		return nil
	}
	return &remaining
}

// setRemainingAfter проставляет remaining_after ближайшим напоминаниям
// лекарств.
func setRemainingAfter(items []models.UpcomingReminderItem, rows []database.ReminderCalendarRow, now time.Time) error {
	medicationRows := make(map[string]database.ReminderCalendarRow)
	var medicationIDs, planIDs []uuid.UUID
	seenPlans := make(map[uuid.UUID]bool)
	for _, row := range rows {
		if row.PlanSource != models.ReminderSourceMedication || !row.PlanSourceID.Valid {
			continue
		}
		medicationRows[row.ID.String()] = row
		if !seenPlans[row.PlanID] {
			seenPlans[row.PlanID] = true
			planIDs = append(planIDs, row.PlanID)
			medicationIDs = append(medicationIDs, row.PlanSourceID.UUID)
		}
	}
	if len(planIDs) == 0 {
		return nil
	}
	medications, err := database.GetMedicationsByIDsWith(database.DB, medicationIDs)
	if err != nil {
		return err
	}
	stats, err := database.GetReminderSetStatsWith(database.DB, planIDs, now)
	if err != nil {
		return err
	}
	open, err := database.ListOpenReminderMomentsWith(database.DB, planIDs)
	if err != nil {
		return err
	}
	for i := range items {
		row, ok := medicationRows[items[i].ID]
		if !ok {
			continue
		}
		medication, found := medications[row.PlanSourceID.UUID]
		if !found {
			continue
		}
		loc, ok := loadTimeZone(row.PlanTZ)
		if !ok {
			loc = time.UTC
		}
		items[i].RemainingAfter = medicationRemainingAfter(medication, loc, stats[row.PlanID].Latest, open[row.PlanID], row.RemindAt, now)
	}
	return nil
}
