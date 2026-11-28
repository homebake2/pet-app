package handlers

import "myauthservice/models"

// dailyStages — расписание из одного ежедневного этапа.
func dailyStages(times ...string) []models.MedicationStage {
	stage := models.MedicationStage{FrequencyType: models.MedicationFrequencyDaily}
	for _, t := range times {
		stage.Times = append(stage.Times, models.MedicationTimeSlot{Time: t})
	}
	return []models.MedicationStage{stage}
}
