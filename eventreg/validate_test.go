package eventreg

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateValue_Valid(t *testing.T) {
	cases := []struct {
		eventType string
		value     string
	}{
		{"weight", `{"amount":4.5}`},
		{"weight", `{"amount":0.001}`},
		{"weight", `{"amount":400}`},
		{"temperature", `{"amount":0,"kind":"environment"}`},
		{"temperature", `{"amount":50,"kind":"body"}`},
		{"feeding", `{"amount":0.01,"unit":"g","food":"dry"}`},
		{"feeding", `{"amount":5000,"unit":"piece","food":"live_prey"}`},
		{"water", `{"amount":0.1}`},
		{"activity", `{"duration_min":1,"kind":"free_range"}`},
		{"activity", `{"duration_min":1440,"kind":"swim","distance_m":0}`},
		{"sleep", `{"duration_min":480}`},
		{"medication", `{"name":"Ципровет"}`},
		{"medication", `{"name":"Ципровет","dose_amount":0.001,"dose_unit":"mcg"}`},
		{"hygiene", `{"procedure":"water_change"}`},
		{"mood", `{"state":"hiding"}`},
		{"urine", `{"status":"normal"}`},
		{"defecation", `{"status":"constipation"}`},
		{"vomit", `{"status":"food_residue"}`},
		{"diarrhea", `{"status":"severe"}`},
		{"other", `{"label":"хромота"}`},
		{"vaccination", `{"name":"Нобивак"}`},
		{"vaccination", `{"name":"Нобивак","vaccination_date":"2098-01-02"}`},
		{"vaccination", `{"name":"Нобивак","vaccination_date":null}`},
		// null в необязательном поле трактуется как отсутствие поля.
		{"activity", `{"duration_min":30,"kind":"walk","distance_m":null}`},
		{"molting", `{"status":"started"}`},
		{"molting", `{"status":"stuck"}`},
		{"molting", `{"status":"completed"}`},
		{"egg_laying", `{"count":1}`},
		{"egg_laying", `{"count":200}`},
		{"egg_laying", `{"count":3,"status":"abnormal"}`},
		{"water_quality", `{"temperature_c":25}`},
		{"water_quality", `{"ph":7}`},
		{"water_quality", `{"ammonia_ppm":0}`},
		{"water_quality", `{"changed_volume_ml":20000}`},
		{"water_quality", `{"temperature_c":25,"ph":7,"ammonia_ppm":0.5,"changed_volume_ml":5000}`},
		{"heat_cycle", `{"phase":"started"}`},
		{"heat_cycle", `{"phase":"ended"}`},
		{"purchase", `{"category":"food","price":1250.5}`},
		{"purchase", `{"category":"other","price":0}`},
	}

	for _, c := range cases {
		if msg := ValidateValue(c.eventType, json.RawMessage(c.value)); msg != "" {
			t.Errorf("%s %s: неожиданная ошибка %q", c.eventType, c.value, msg)
		}
	}
}

func TestValidateValue_Invalid(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		value     string
	}{
		{"неизвестный тип", "food", `{"amount":1}`},
		{"пустое значение", "weight", ``},
		{"не объект", "weight", `"4.5"`},
		{"массив", "weight", `[1]`},
		{"null", "weight", `null`},
		{"нет обязательного поля", "weight", `{}`},
		{"лишнее поле", "weight", `{"amount":5,"label":"x"}`},
		{"поле не того типа", "weight", `{"amount":"5"}`},
		{"ниже диапазона", "weight", `{"amount":0}`},
		{"выше диапазона", "weight", `{"amount":400.1}`},
		{"temperature без kind", "temperature", `{"amount":38}`},
		{"temperature с чужим kind", "temperature", `{"amount":38,"kind":"walk"}`},
		{"feeding без unit", "feeding", `{"amount":100,"food":"dry"}`},
		{"feeding с чужим food", "feeding", `{"amount":100,"unit":"g","food":"pizza"}`},
		{"water вне диапазона", "water", `{"amount":5000.1}`},
		{"activity distance вне диапазона", "activity", `{"duration_min":30,"kind":"walk","distance_m":100001}`},
		{"sleep вне диапазона", "sleep", `{"duration_min":1441}`},
		{"medication доза без единицы", "medication", `{"name":"Ципровет","dose_amount":1}`},
		{"medication единица без дозы", "medication", `{"name":"Ципровет","dose_unit":"mg"}`},
		{"medication пустое имя", "medication", `{"name":"   "}`},
		{"medication длинное имя", "medication", `{"name":"` + strings.Repeat("x", 101) + `"}`},
		{"hygiene с чужой процедурой", "hygiene", `{"procedure":"calm"}`},
		{"mood с чужим состоянием", "mood", `{"state":"bath"}`},
		{"status вне словаря", "urine", `{"status":"много"}`},
		{"other пустой label", "other", `{"label":""}`},
		{"other длинный label", "other", `{"label":"` + strings.Repeat("x", 51) + `"}`},
		{"vaccination без name", "vaccination", `{}`},
		{"vaccination пустое name", "vaccination", `{"name":"  "}`},
		{"vaccination длинное name", "vaccination", `{"name":"` + strings.Repeat("x", 101) + `"}`},
		{"vaccination не дата", "vaccination", `{"name":"x","vaccination_date":"2098-01-02T10:00:00Z"}`},
		{"vaccination_at больше не допускается", "vaccination", `{"name":"x","vaccination_at":"2098-01-02T10:00:00Z"}`},
		{"vaccination vaccination_date не строка", "vaccination", `{"name":"x","vaccination_date":5}`},
		{"vaccination лишнее поле", "vaccination", `{"name":"x","label":"y"}`},
		{"обязательное поле как null", "weight", `{"amount":null}`},
		{"molting без status", "molting", `{}`},
		{"molting с чужим status", "molting", `{"status":"active"}`},
		{"egg_laying без count", "egg_laying", `{"status":"normal"}`},
		{"egg_laying count ниже диапазона", "egg_laying", `{"count":0}`},
		{"egg_laying count выше диапазона", "egg_laying", `{"count":201}`},
		{"egg_laying с чужим status", "egg_laying", `{"count":1,"status":"complicated"}`},
		{"egg_laying count не целое", "egg_laying", `{"count":1.5}`},
		{"water_quality пустое value", "water_quality", `{}`},
		{"water_quality temperature_c вне диапазона", "water_quality", `{"temperature_c":40.1}`},
		{"water_quality ph вне диапазона", "water_quality", `{"ph":14.1}`},
		{"water_quality ammonia_ppm вне диапазона", "water_quality", `{"ammonia_ppm":10.1}`},
		{"water_quality changed_volume_ml вне диапазона", "water_quality", `{"changed_volume_ml":200001}`},
		{"water_quality лишнее поле", "water_quality", `{"ph":7,"salinity":1}`},
		{"heat_cycle без phase", "heat_cycle", `{}`},
		{"heat_cycle с чужой phase", "heat_cycle", `{"phase":"peak"}`},
		{"purchase без category", "purchase", `{"price":10}`},
		{"purchase без price", "purchase", `{"category":"food"}`},
		{"purchase с чужой category", "purchase", `{"category":"car","price":10}`},
		{"purchase отрицательная price", "purchase", `{"category":"food","price":-1}`},
		{"purchase price выше диапазона", "purchase", `{"category":"food","price":10000001}`},
		{"purchase лишнее поле", "purchase", `{"category":"food","price":10,"label":"x"}`},
	}

	for _, c := range cases {
		if msg := ValidateValue(c.eventType, json.RawMessage(c.value)); msg == "" {
			t.Errorf("%s: ожидалась ошибка валидации", c.name)
		}
	}
}

// Сообщение об ошибке обязано называть проблемное поле — иначе клиент не
// сможет показать пользователю, что именно исправить.
func TestValidateValue_MessageNamesField(t *testing.T) {
	msg := ValidateValue("weight", json.RawMessage(`{"amount":5,"unit":"g"}`))
	if !strings.Contains(msg, "unit") {
		t.Fatalf("сообщение об ошибке не называет лишнее поле: %q", msg)
	}
}
