package handlers

import "net/http"

// NewMux строит http.ServeMux с зарегистрированными маршрутами сервиса.
// Вынесено из main.go, чтобы интеграционные тесты могли поднять тот же
// набор роутов поверх httptest.Server, не дублируя список.
func NewMux() *http.ServeMux {
	mux := http.NewServeMux()
	// Проверка живости для монитора доступности и health check хостинга
	// (без авторизации, вне OpenAPI-контракта мобильного клиента).
	mux.HandleFunc("/healthz", HealthHandler)
	mux.HandleFunc("/auth/register", RegisterHandler)
	mux.HandleFunc("/auth/login", LoginHandler)
	mux.HandleFunc("/auth/refresh", RefreshTokenHandler)
	mux.HandleFunc("/auth/logout", LogoutHandler)
	mux.HandleFunc("/auth/guest", GuestHandler)
	mux.HandleFunc("/profile", ProfileHandler)
	mux.HandleFunc("/pet/", PetByIDHandler)
	mux.HandleFunc("/pet", PetHandler)
	// Передача питомца по коду (см. handlers/pet_transfer.go); создание,
	// просмотр и отмена передачи живут в PetByIDHandler (/pet/{id}/transfer).
	mux.HandleFunc("/pet-codes/preview", PetCodePreviewHandler)
	mux.HandleFunc("/pet-transfers/accept", PetTransferAcceptHandler)
	mux.HandleFunc("/pet-transfers/decline", PetTransferDeclineHandler)
	// Доступ к питомцу по коду приглашения и уведомления о потере доступа (см.
	// handlers/pet_access.go); выдача, участники и отказ от доступа живут в
	// PetByIDHandler (/pet/{id}/access...).
	mux.HandleFunc("/pet-access-invites/accept", PetAccessInviteAcceptHandler)
	mux.HandleFunc("/pet-access-invites/decline", PetAccessInviteDeclineHandler)
	mux.HandleFunc("/pet-access-notices/", PetAccessNoticeHandler)
	mux.HandleFunc("/events", CreateEventHandler)
	// Точный путь /events/stats выигрывает у поддерева /events/ в ServeMux,
	// поэтому агрегация не попадает в обработчик /events/{id}.
	mux.HandleFunc("/events/stats", GetEventStatsHandler)
	mux.HandleFunc("/events/stats/counts", GetEventStatsCountsHandler)
	mux.HandleFunc("/events/", EventIDResponseHandler) // PATCH /events/{id} — частичное обновление
	mux.HandleFunc("/activities", GetActivitiesHandler)
	mux.HandleFunc("/activities/calendar", GetActivitiesCalendarHandler)
	mux.HandleFunc("/activities/day", GetActivitiesDayHandler)
	mux.HandleFunc("/import/local-data", ImportLocalDataHandler)
	// Напоминания (см. handlers/reminders.go). Точный путь
	// /reminders/upcoming выигрывает у поддерева /reminders/ в ServeMux.
	mux.HandleFunc("/reminder-plans", ReminderPlansHandler)
	mux.HandleFunc("/reminder-plans/", ReminderPlanByIDHandler)
	mux.HandleFunc("/reminders/upcoming", RemindersUpcomingHandler)
	mux.HandleFunc("/reminders/", ReminderByIDHandler)
	// Ведпаспорт (медкарта питомца, см. handlers/vetpassport.go): списки/
	// создание и /pet/{id}/vetpassport/files живут в PetByIDHandler, здесь —
	// маршруты по собственному id записи, включая действия
	// /vet-visits/{id}/complete и /medications/{id}/reminders|finish|resume.
	// Точный путь /vaccinations/bulk выигрывает у поддерева /vaccinations/.
	mux.HandleFunc("/vaccinations/bulk", CreateVaccinationBulkHandler)
	mux.HandleFunc("/vaccinations/complete", CompleteVaccinationsHandler)
	mux.HandleFunc("/vaccinations/", VaccinationByIDHandler)
	mux.HandleFunc("/diseases/", DiseaseByIDHandler)
	mux.HandleFunc("/vet-visits/", VetVisitByIDHandler)
	mux.HandleFunc("/allergies/", AllergyByIDHandler)
	mux.HandleFunc("/medications/", MedicationByIDHandler)
	// Точный путь /files/upload-url выигрывает у поддерева /files/ в
	// ServeMux, поэтому не попадает в FilesByIDHandler — та же идиома, что и
	// у /events/stats против /events/.
	mux.HandleFunc("/banner", GetBannerHandler)
	mux.HandleFunc("/widget", GetWidgetHandler)
	// Публичная конфигурация приложения (без авторизации, см. handlers/config.go).
	mux.HandleFunc("/config", GetConfigHandler)
	// Статус и принятие условий использования и согласия на обработку
	// персональных данных (см. handlers/consent.go).
	mux.HandleFunc("/consents", ConsentsHandler)
	// Актуальные тексты документов без авторизации (нужны на экране входа).
	mux.HandleFunc("/consent-documents", ConsentDocumentsHandler)
	// Admin-методы управления баннерами: доступ по X-Admin-Key (переменная
	// окружения ADMIN_KEY); без ключа в конфигурации отвечают 404.
	mux.HandleFunc("/admin/banner", AdminBannerCollectionHandler)
	mux.HandleFunc("/admin/banner/", AdminBannerByIDHandler)
	// Методы сайта pet-web: доступ по X-Api-Key (переменная окружения
	// WEB_API_KEY); без ключа в конфигурации отвечают 404.
	mux.HandleFunc("/web/suggestions", CreateWebSuggestionHandler)
	mux.HandleFunc("/files/upload-url", FilesUploadUrlHandler)
	mux.HandleFunc("/files/", FilesByIDHandler)
	return mux
}
