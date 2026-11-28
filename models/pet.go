package models

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Лимиты длины текстовых полей питомца при создании (POST /pet) и
// обновлении (PUT /pet/{id}) — общие для обоих эндпоинтов.
const (
	PetNameMaxLen            = 100
	PetNotesMaxLen           = 1000
	PetBreedMaxLen           = 100
	PetBreedCustomMaxLen     = 100
	PetColorMaxLen           = 100
	PetMicrochipNumberMaxLen = 50
	PetRingNumberMaxLen      = 50
)

// PetBreedOther — значение breed «Другая»: единственное, при котором допустимо
// собственное название породы breed_custom. Остальные значения breed —
// идентификаторы пород из клиентского справочника, сервер их не интерпретирует.
const PetBreedOther = "other"

// ValidateBreedCustom проверяет собственное название породы относительно
// итогового значения breed: не длиннее PetBreedCustomMaxLen символов и
// допустимо только при breed = "other". Пустое после trim название не
// проверяется — оно трактуется как отсутствие (см. NormalizeBreedCustom).
// Возвращает текст ошибки валидации или пустую строку.
func ValidateBreedCustom(breed, custom *string) string {
	if custom == nil || strings.TrimSpace(*custom) == "" {
		return ""
	}
	if utf8.RuneCountInString(strings.TrimSpace(*custom)) > PetBreedCustomMaxLen {
		return "Поле breed_custom превышает допустимую длину"
	}
	if breed == nil || *breed != PetBreedOther {
		return "Поле breed_custom допустимо только при breed = other"
	}
	return ""
}

// NormalizeBreedCustom обрезает пробелы по краям собственного названия
// породы; пустое название превращается в nil (в БД — NULL).
func NormalizeBreedCustom(custom *string) *string {
	if custom == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*custom)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// Диапазоны значений профильных числовых полей питомца по видам (см.
// «Профильные поля питомца по видам»).
const (
	PetEnclosureVolumeLMin = 0.1
	PetEnclosureVolumeLMax = 5000
	PetGroupSizeMin        = 1
	PetGroupSizeMax        = 10000
)

// MaxEventPets — потолок числа питомцев одной записи (события или настроек
// напоминания).
const MaxEventPets = 10

// CreateEventRequest — тело запроса POST /events. Value — типизированный
// объект, форма которого определяется Type (см. пакет eventreg); хранится и
// передаётся как сырой JSON, чтобы одна и та же структура обслуживала все
// типы события без ветвления по типу в моделях. PetIDs — от 1 до 10
// различных питомцев пользователя: запись одна на всех.
type CreateEventRequest struct {
	PetIDs []string        `json:"pet_ids"`         // обязательный
	Date   string          `json:"date"`            // обязательный
	Type   string          `json:"type"`            // обязательный
	Notes  *string         `json:"notes,omitempty"` // необязательный
	Value  json.RawMessage `json:"value"`           // обязательный
	// MedicationID — лекарство, с которым связано событие: факт приёма
	// (type=medication) или покупка лекарства.
	MedicationID *string `json:"medication_id,omitempty"`
	// HasTime не принимается: POST /events создаёт только события со временем.
	// Поле нужно, чтобы отличить его присутствие в теле (400).
	HasTime *bool `json:"has_time,omitempty"`
}

// EventFields — общие поля факта, не зависящие от набора питомцев; именно
// они вставляются в строку event.
type EventFields struct {
	Date  string
	Type  string
	Notes *string
	Value json.RawMessage
	// DateOnly — событие без времени (has_time = false): Date — календарная
	// дата YYYY-MM-DDT00:00:00Z.
	DateOnly bool
	// MedicationID — лекарство, с которым связано событие.
	MedicationID uuid.NullUUID
}

// Fields возвращает общие поля запроса создания события. Ссылку на лекарство
// проставляет вызывающий код после проверки (см. handlers.resolveEventMedication).
func (r CreateEventRequest) Fields() EventFields {
	return EventFields{Date: r.Date, Type: r.Type, Notes: r.Notes, Value: r.Value}
}

// UpdateEventRequest — тело запроса PATCH /events/{id}. Value заменяется
// целиком; слияние вложенных полей объекта не поддерживается. PetIDs — если
// передан, желаемый полный набор видимых питомцев события (привязка и
// отвязка).
type UpdateEventRequest struct {
	PetIDs *[]string        `json:"pet_ids,omitempty"` // необязательный
	Date   *string          `json:"date,omitempty"`    // необязательный
	Type   *string          `json:"type,omitempty"`    // необязательный
	Notes  *string          `json:"notes,omitempty"`   // необязательный
	Value  *json.RawMessage `json:"value,omitempty"`   // необязательный
	// HasTime не принимается: признак события без времени при PATCH
	// сохраняется. Поле нужно, чтобы отличить его присутствие в теле (400).
	HasTime *bool `json:"has_time,omitempty"`
}

// EventPetRef — питомец записи в ответах API (EventPetRef в спецификации).
type EventPetRef struct {
	PetID   string `json:"pet_id"`
	PetName string `json:"pet_name"`
}

// EventAuthor — автор записи в ответах API: имя из профиля (при отсутствии
// профиля — логин) и признак «запись создал сам текущий пользователь».
// Поле author ответа равно null, пока записью пользуется один человек.
type EventAuthor struct {
	Name string `json:"name"`
	IsMe bool   `json:"is_me"`
}

type EventResponse struct {
	ID    string          `json:"id"`
	Date  string          `json:"date"`
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
	Notes *string         `json:"notes,omitempty"`
	// HasTime — false у события без времени (Date — календарная дата
	// YYYY-MM-DDT00:00:00Z).
	HasTime bool `json:"has_time"`
	// Pets — видимые (не мягко удалённые) питомцы события.
	Pets []EventPetRef `json:"pets"`
	// Author — автор события; null, если ни одним из видимых питомцев не
	// пользуются несколько человек.
	Author *EventAuthor `json:"author"`
	// Files — прикреплённые файлы события (фото и документы), в порядке
	// position, не более 10 элементов (см. «Файлы события — Backend»).
	Files []EventFileItem `json:"files"`
	// MedicationID — лекарство, с которым связано событие; null, если связи
	// нет.
	MedicationID *string `json:"medication_id"`
}

// EventDB — строка event. Питомцы события хранятся в event_pet и читаются
// отдельно.
type EventDB struct {
	ID     uuid.UUID
	UserID uuid.UUID
	Date   time.Time
	Type   string
	Notes  sql.NullString
	Value  json.RawMessage
	// HasTime — false у события без времени.
	HasTime bool
	// MedicationID — лекарство, с которым связано событие.
	MedicationID uuid.NullUUID
	DeletedAt    sql.NullTime
}

// knownSpeciesValues — закрытый набор значений species, распознаваемых для
// целей применимости типа события к виду питомца (см. eventreg). Поле
// species само по себе остаётся свободным текстом при создании/обновлении
// питомца — этот набор используется только справочно (раньше был закрытым
// перечислением поля icon, которое было удалено из API целиком).
var knownSpeciesValues = map[string]bool{
	"DOG":           true,
	"CAT":           true,
	"HAMSTER":       true,
	"GUINEA_PIG":    true,
	"RABBIT":        true,
	"PARROT":        true,
	"CANARY":        true,
	"FISH":          true,
	"TURTLE":        true,
	"RAT":           true,
	"MOUSE":         true,
	"FERRET":        true,
	"WEASEL":        true,
	"HEDGEHOG":      true,
	"CHINCHILLA":    true,
	"MINI_PIG":      true,
	"MINI_GOAT":     true,
	"CHICKEN":       true,
	"DUCK":          true,
	"PIGEON":        true,
	"IGUANA":        true,
	"GECKO":         true,
	"BEARDED_AGAMA": true,
	"SNAKE":         true,
	"PYTHON":        true,
	"FROG":          true,
	"AXOLOTL":       true,
	"TARANTULA":     true,
	"HERMIT_CRAB":   true,
	"ANT_FARM":      true,
	"SNAIL":         true,
	"OTHER":         true,
}

// IsKnownSpeciesValue сообщает, входит ли значение species в закрытый
// справочник видов, используемый для проверки применимости типа события
// (см. eventreg.IsApplicableToSpecies). Не является ограничением на
// произвольный ввод поля species при создании/обновлении питомца.
func IsKnownSpeciesValue(species string) bool {
	return knownSpeciesValues[species]
}

var allowedGenders = map[string]bool{
	"male":   true,
	"female": true,
	"other":  true,
}

func IsValidGender(gender string) bool {
	return allowedGenders[gender]
}

var allowedHabitations = map[string]bool{
	"indoor":  true,
	"outside": true,
	"both":    true,
}

func IsValidHabitation(habitation string) bool {
	return allowedHabitations[habitation]
}

var allowedWaterTypes = map[string]bool{
	"freshwater": true,
	"saltwater":  true,
}

// IsValidWaterType проверяет значение профильного поля water_type (см.
// «Профильные поля питомца по видам», «Справочник значений»).
func IsValidWaterType(waterType string) bool {
	return allowedWaterTypes[waterType]
}

// CreatePetRequest — тело запроса POST /pet.
type CreatePetRequest struct {
	Name       string  `json:"name"`                 // обязательное
	Gender     *string `json:"gender,omitempty"`     // перечисление
	Species    string  `json:"species"`              // обязательное
	BirthDate  *string `json:"birth_date,omitempty"` // дата в формате "YYYY-MM-DD"
	Color      *string `json:"color,omitempty"`
	Sterilized *bool   `json:"sterilized,omitempty"`
	Habitation *string `json:"habitation,omitempty"` // enum: indoor, outside, both
	Notes      *string `json:"notes,omitempty"`
	Breed      *string `json:"breed,omitempty"`
	// BreedCustom — собственное название породы, допустимо только при
	// breed = "other".
	BreedCustom *string `json:"breed_custom,omitempty"`
	// Weight — вес питомца в кг (0.001–400), опционально; НЕ сохраняется как
	// поле питомца. При передаче сервер создаёт событие типа weight со
	// значением amount=weight (см. «Вес питомца — Backend»).
	Weight *float64 `json:"weight,omitempty"`
	// Профильные поля питомца по видам — все опциональны для любого species,
	// применимость к группе вида — только клиентское правило видимости формы
	// (см. «Профильные поля питомца по видам»).
	Microchipped     *bool    `json:"microchipped,omitempty"`
	MicrochipNumber  *string  `json:"microchip_number,omitempty"`
	Ringed           *bool    `json:"ringed,omitempty"`
	RingNumber       *string  `json:"ring_number,omitempty"`
	UVLampRequired   *bool    `json:"uv_lamp_required,omitempty"`
	WaterType        *string  `json:"water_type,omitempty"`
	EnclosureVolumeL *float64 `json:"enclosure_volume_l,omitempty"`
	GroupSize        *int     `json:"group_size,omitempty"`
}

// PetPhoto — элемент photos детального ответа питомца: file_id нужен клиенту
// для DELETE /files/{file_id} и POST /files/{file_id}/make-first, url — presigned
// GET URL.
type PetPhoto struct {
	FileID string `json:"file_id"`
	URL    string `json:"url"`
}

type PetItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Breed   string `json:"breed"`
	Species string `json:"species"`
	// BreedCustom — собственное название породы, задано только при
	// breed = "other".
	BreedCustom *string `json:"breed_custom,omitempty"`
	// PhotoURL — presigned GET URL на текущую фотографию питомца (owner_type
	// = "pet_photo" в generic-механизме файлов сущностей); null, если
	// фотографии нет. См. «Фотография питомца — Backend».
	PhotoURL *string `json:"photo_url"`
	// Access — роль текущего пользователя у питомца: owner, full или view.
	Access string `json:"access"`
	// Owner — владелец питомца.
	Owner PetOwnerRef `json:"owner"`
	// Task — дело питомца для списка; отсутствует, когда дел нет.
	Task *PetListTask `json:"task,omitempty"`
}

// PetListTaskHorizon — насколько вперёд список питомцев показывает ближайшее
// напоминание.
const PetListTaskHorizon = 7 * 24 * time.Hour

// PetListTask — незавершённое напоминание в элементе ответа GET /pet.
type PetListTask struct {
	ReminderID  string          `json:"reminder_id"`
	Type        string          `json:"type"`
	Value       json.RawMessage `json:"value"`
	RemindAt    string          `json:"remind_at"`
	SourceTitle *string         `json:"source_title,omitempty"`
}

// PetOwnerRef — владелец питомца в ответах API: id (pet.user_id) и имя
// (first_name и last_name профиля через пробел, при их отсутствии — логин).
type PetOwnerRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PetAccessLostItem — уведомление о потере доступа в ответе GET /pet: только
// снимок имени и вида питомца.
type PetAccessLostItem struct {
	PetID      string `json:"pet_id"`
	Name       string `json:"name"`
	Species    string `json:"species"`
	Reason     string `json:"reason"`
	OccurredAt string `json:"occurred_at"`
}

type PetResponse struct {
	Items []PetItem `json:"items"`
	// AccessLost — уведомления текущего пользователя о потере доступа; пустой
	// массив, если уведомлений нет.
	AccessLost []PetAccessLostItem `json:"access_lost"`
}

type PetDB struct {
	ID    uuid.UUID      `db:"id"`
	Name  string         `db:"name"`
	Breed sql.NullString `db:"breed"`
	// BreedCustom — pet.breed_custom.
	BreedCustom sql.NullString `db:"breed_custom"`
	Species     string         `db:"species"`
	// Access — роль текущего пользователя у питомца: owner, full или view.
	Access string `db:"access"`
	// OwnerID — pet.user_id.
	OwnerID string `db:"owner_id"`
}

type PetIdResponse struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Gender     *string `json:"gender,omitempty"`
	Species    string  `json:"species"`
	BirthDate  *string `json:"birth_date,omitempty"`
	Color      *string `json:"color,omitempty"`
	Sterilized bool    `json:"sterilized"`
	Habitation *string `json:"habitation,omitempty"`
	Notes      *string `json:"notes,omitempty"`
	IsDeleted  bool    `json:"is_deleted"`
	Breed      *string `json:"breed,omitempty"`
	// BreedCustom — собственное название породы, задано только при
	// breed = "other".
	BreedCustom *string `json:"breed_custom,omitempty"`
	// Access — роль текущего пользователя у питомца: owner, full или view.
	Access string `json:"access"`
	// Shared — питомцем пользуются несколько человек: у него есть хотя бы
	// один участник (для участника всегда true).
	Shared bool `json:"shared"`
	// Owner — владелец питомца.
	Owner PetOwnerRef `json:"owner"`
	// Photos — фотографии питомца по position ASC (не более 5), пустой массив,
	// если их нет; PhotoURL — url первой (основной) или null. Вычисляются на
	// чтении join'ом к таблице file, сама таблица pet полем для фотографии не
	// дополняется (см. «Фотография питомца — Backend»).
	Photos   []PetPhoto `json:"photos"`
	PhotoURL *string    `json:"photo_url"`
	// PhotoFileID — deprecated, для старых клиентов: file_id первой фотографии
	// (photos[0].file_id) или null.
	PhotoFileID *string `json:"photo_file_id"`
	// Weight — текущий вес питомца в кг, вычисляется как amount последнего по
	// date_time события типа weight; null, если таких событий нет. Не
	// хранится как отдельное поле питомца (см. «Вес питомца — Backend»).
	Weight *float64 `json:"weight"`
	// Профильные поля питомца по видам; null, если не заданы (см. «Профильные
	// поля питомца по видам»).
	Microchipped     *bool    `json:"microchipped,omitempty"`
	MicrochipNumber  *string  `json:"microchip_number,omitempty"`
	Ringed           *bool    `json:"ringed,omitempty"`
	RingNumber       *string  `json:"ring_number,omitempty"`
	UVLampRequired   *bool    `json:"uv_lamp_required,omitempty"`
	WaterType        *string  `json:"water_type,omitempty"`
	EnclosureVolumeL *float64 `json:"enclosure_volume_l,omitempty"`
	GroupSize        *int     `json:"group_size,omitempty"`
}

type PetIdDB struct {
	ID               uuid.UUID
	Name             string
	Gender           sql.NullString
	Species          string
	BirthDate        sql.NullTime
	Color            sql.NullString
	Sterilized       sql.NullBool
	Habitation       sql.NullString
	Notes            sql.NullString
	DeletedAt        sql.NullTime
	Breed            sql.NullString
	BreedCustom      sql.NullString
	Microchipped     sql.NullBool
	MicrochipNumber  sql.NullString
	Ringed           sql.NullBool
	RingNumber       sql.NullString
	UVLampRequired   sql.NullBool
	WaterType        sql.NullString
	EnclosureVolumeL sql.NullFloat64
	GroupSize        sql.NullInt64
}

// UpdatePetRequest — тело запроса PUT /pet/{id}.
type UpdatePetRequest struct {
	Name       *string `json:"name,omitempty"`
	Gender     *string `json:"gender,omitempty"`
	Species    *string `json:"species,omitempty"`
	BirthDate  *string `json:"birth_date,omitempty"`
	Color      *string `json:"color,omitempty"`
	Sterilized *bool   `json:"sterilized,omitempty"`
	Habitation *string `json:"habitation,omitempty"`
	Notes      *string `json:"notes,omitempty"`
	IsDeleted  *bool   `json:"is_deleted,omitempty"`
	Breed      *string `json:"breed,omitempty"`
	// BreedCustom — собственное название породы, допустимо только при итоговом
	// breed = "other": отсутствие ключа не меняет значение, пустая строка
	// очищает поле. При смене breed на значение, отличное от "other", поле
	// очищается автоматически.
	BreedCustom *string `json:"breed_custom,omitempty"`
	// Weight — вес питомца в кг (0.001–400), опционально и nullable.
	// Отсутствие ключа и явный null равнозначны: событие weight не
	// создаётся. Очистки веса через этот эндпоинт нет — только передача
	// нового числа создаёт новое событие weight (см. «Вес питомца — Backend»).
	Weight *float64 `json:"weight,omitempty"`
	// Профильные поля питомца по видам (см. «Профильные поля питомца по
	// видам», «Редактирование питомца — Backend»). Булевы поля — обычные
	// *bool (отсутствие ключа не меняет значение). Строковые поля
	// (MicrochipNumber, RingNumber) очищаются пустой строкой "".
	Microchipped    *bool   `json:"microchipped,omitempty"`
	MicrochipNumber *string `json:"microchip_number,omitempty"`
	Ringed          *bool   `json:"ringed,omitempty"`
	RingNumber      *string `json:"ring_number,omitempty"`
	UVLampRequired  *bool   `json:"uv_lamp_required,omitempty"`

	// WaterType, EnclosureVolumeL, GroupSize — nullable enum/числовые поля,
	// где "отсутствие ключа" и "явный null" должны различаться (отсутствие
	// ключа не меняет значение, явный null очищает поле) — тип не позволяет
	// использовать пустую строку как признак очистки. Значение по этим полям заполняется при декодировании тела
	// запроса как обычно (nil как для absent, так и для null); отдельно, до
	// вызова database.UpdatePet, обработчик (см. handlers.UpdatePetHandler)
	// разбирает тело запроса как map[string]json.RawMessage и заполняет
	// соответствующий Clear*-флаг, если ключ присутствует и его значение —
	// буквально "null". Флаги не участвуют в JSON (де)сериализации.
	WaterType             *string  `json:"water_type,omitempty"`
	ClearWaterType        bool     `json:"-"`
	EnclosureVolumeL      *float64 `json:"enclosure_volume_l,omitempty"`
	ClearEnclosureVolumeL bool     `json:"-"`
	GroupSize             *int     `json:"group_size,omitempty"`
	ClearGroupSize        bool     `json:"-"`
}

// ApplyExplicitNullClears разбирает сырое тело запроса PUT /pet/{id} и
// заставляет Clear*-флаги для тех из трёх nullable enum/числовых
// профильных полей (water_type, enclosure_volume_l, group_size), что
// присутствуют в теле запроса как явный JSON null — в отличие от
// отсутствия ключа, которое не должно менять сохранённое значение (см.
// «Редактирование питомца — Backend»). Вызывается один раз сразу после
// json.Unmarshal(body, &req) с тем же телом запроса.
func (r *UpdatePetRequest) ApplyExplicitNullClears(rawBody []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &raw); err != nil {
		return err
	}

	isExplicitNull := func(key string) bool {
		value, present := raw[key]
		return present && string(value) == "null"
	}

	r.ClearWaterType = isExplicitNull("water_type")
	r.ClearEnclosureVolumeL = isExplicitNull("enclosure_volume_l")
	r.ClearGroupSize = isExplicitNull("group_size")

	return nil
}

// WidgetUpcomingReminder — ближайшее напоминание питомца в ответе GET /widget.
type WidgetUpcomingReminder struct {
	Type     string `json:"type"`
	RemindAt string `json:"remind_at"`
}

// WidgetQuickAction — кнопка быстрого действия: тип события и значение value
// по умолчанию, с которым оно создаётся одним нажатием.
type WidgetQuickAction struct {
	Type  string            `json:"type"`
	Value map[string]string `json:"value"`
}

// WidgetPet — питомец в ответе GET /widget.
type WidgetPet struct {
	ID                string                   `json:"id"`
	Name              string                   `json:"name"`
	Species           string                   `json:"species"`
	PhotoURL          *string                  `json:"photo_url"`
	UpcomingReminders []WidgetUpcomingReminder `json:"upcoming_reminders"`
	QuickActions      []WidgetQuickAction      `json:"quick_actions"`
}

type WidgetResponse struct {
	Items []WidgetPet `json:"items"`
}
