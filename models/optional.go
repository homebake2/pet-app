package models

import "encoding/json"

// OptionalField различает три состояния nullable-поля PATCH-запроса:
// поле отсутствует в теле (Set=false), поле передано как JSON null
// (Set=true, Value=nil), поле передано со значением (Set=true, Value=&v).
// Обычный *T через encoding/json первые два состояния не различает.
type OptionalField[T any] struct {
	Set   bool
	Value *T
}

func (o *OptionalField[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	if string(data) == "null" {
		o.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

// MarshalJSON нужен тестовым хелперам, которые строят тело PATCH-запроса в Go:
// в паре с тегом `omitzero` незаданное поле в тело не попадает, а
// {Set:true, Value:nil} сериализуется как null.
func (o OptionalField[T]) MarshalJSON() ([]byte, error) {
	if !o.Set || o.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}
