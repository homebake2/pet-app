-- Переработка Ветпаспорта: этапы расписания лекарства, состояния болезней с
-- историей, визиты со временем, стоимостью, состоянием и фактом в календаре,
-- связи записей, ссылка события на лекарство. Кондиция питомца удаляется
-- вместе с функцией.

-- Кондиция питомца удалена из продукта.
ALTER TABLE pet DROP COLUMN body_condition;

-- ---------------------------------------------------------------------------
-- Болезни
-- ---------------------------------------------------------------------------
ALTER TABLE disease
    ADD COLUMN is_chronic    boolean NOT NULL DEFAULT false,
    ADD COLUMN resolved_date date    NULL;

ALTER TABLE disease
    ADD CONSTRAINT disease_remission_chk CHECK (status <> 'remission' OR is_chronic),
    ADD CONSTRAINT disease_resolved_chk  CHECK (resolved_date IS NULL OR status = 'cured');

CREATE TABLE disease_state_change (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    disease_id uuid        NOT NULL REFERENCES disease(id) ON DELETE CASCADE,
    status     text        NOT NULL CHECK (status IN ('active', 'remission', 'cured')),
    date       date        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX disease_state_change_disease_idx ON disease_state_change (disease_id, date, created_at);

-- История существующих болезней: текущее состояние с даты диагноза.
INSERT INTO disease_state_change (disease_id, status, date, created_at)
SELECT id, status, diagnosed_date, created_at FROM disease;

-- ---------------------------------------------------------------------------
-- Визиты к ветеринару
-- ---------------------------------------------------------------------------
ALTER TABLE vet_visit
    ADD COLUMN visit_time        time          NULL,
    ADD COLUMN cost              numeric(10,2) NULL CHECK (cost >= 0 AND cost <= 10000000),
    ADD COLUMN previous_visit_id uuid          NULL REFERENCES vet_visit(id) ON DELETE SET NULL,
    ADD COLUMN completed_at      timestamptz   NULL,
    ADD COLUMN event_id          uuid          NULL;

CREATE INDEX vet_visit_previous_visit_idx ON vet_visit (previous_visit_id) WHERE previous_visit_id IS NOT NULL;

-- Визиты с прошедшей или сегодняшней (по UTC) датой считаются состоявшимися и
-- получают факт календаря без времени. Мягко удалённые визиты не трогаются:
-- у удалённой записи не должно появиться видимого факта.
UPDATE vet_visit v
SET completed_at = v.created_at,
    event_id     = gen_random_uuid()
WHERE v.deleted_at IS NULL
  AND v.visit_date <= (now() AT TIME ZONE 'UTC')::date;

INSERT INTO event (id, user_id, date_time, type, value, has_time)
SELECT v.event_id,
       COALESCE(v.user_id, p.user_id),
       v.visit_date::timestamp AT TIME ZONE 'UTC',
       'vet_visit',
       jsonb_build_object('reason', v.reason)
           || CASE
                  WHEN COALESCE(v.clinic, '') = '' THEN '{}'::jsonb
                  ELSE jsonb_build_object('clinic', v.clinic)
              END,
       false
FROM vet_visit v
JOIN pet p ON p.id = v.pet_id
WHERE v.event_id IS NOT NULL;

INSERT INTO event_pet (event_id, pet_id, position)
SELECT v.event_id, v.pet_id, 1 FROM vet_visit v WHERE v.event_id IS NOT NULL;

ALTER TABLE vet_visit
    ADD CONSTRAINT vet_visit_event_id_fkey FOREIGN KEY (event_id) REFERENCES event(id) ON DELETE SET NULL;

CREATE INDEX vet_visit_event_id_idx ON vet_visit (event_id) WHERE event_id IS NOT NULL;

-- ---------------------------------------------------------------------------
-- Лекарства: расписание из этапов
-- ---------------------------------------------------------------------------
ALTER TABLE medication
    ADD COLUMN as_needed         boolean NULL,
    ADD COLUMN stages            jsonb   NULL,
    ADD COLUMN finished_on       date    NULL,
    ADD COLUMN reminders_enabled boolean NOT NULL DEFAULT false,
    ADD COLUMN vet_visit_id      uuid    NULL REFERENCES vet_visit(id) ON DELETE SET NULL;

-- Строка без даты начала или без времён приёма расписания не задаёт и
-- переносится как «по необходимости».
UPDATE medication
SET as_needed = (frequency_type = 'as_needed'
                 OR start_date IS NULL
                 OR times IS NULL
                 OR jsonb_typeof(times) <> 'array'
                 OR jsonb_array_length(times) = 0);

-- Расписание существующего лекарства — единственный этап без длительности:
-- его конец задаёт end_date.
UPDATE medication
SET stages = jsonb_build_array(
        jsonb_build_object('frequency_type', frequency_type, 'times', times)
        || CASE
               WHEN frequency_type = 'specific_days' THEN jsonb_build_object('weekdays', weekdays)
               ELSE '{}'::jsonb
           END
        || CASE
               WHEN frequency_type = 'every_n_days' THEN jsonb_build_object('interval_days', interval_days)
               ELSE '{}'::jsonb
           END
    )
WHERE NOT as_needed;

UPDATE medication SET start_date = NULL, end_date = NULL WHERE as_needed;

UPDATE medication SET reminders_enabled = true WHERE reminder_plan_id IS NOT NULL;

ALTER TABLE medication
    ALTER COLUMN as_needed SET NOT NULL,
    DROP COLUMN frequency_type,
    DROP COLUMN weekdays,
    DROP COLUMN interval_days,
    DROP COLUMN times,
    ADD CONSTRAINT medication_stages_chk     CHECK (as_needed = (stages IS NULL)),
    ADD CONSTRAINT medication_start_date_chk CHECK (as_needed = (start_date IS NULL)),
    ADD CONSTRAINT medication_end_date_chk   CHECK (NOT as_needed OR end_date IS NULL);

CREATE INDEX medication_vet_visit_id_idx ON medication (vet_visit_id) WHERE vet_visit_id IS NOT NULL;

-- ---------------------------------------------------------------------------
-- Связи записей Ветпаспорта
-- ---------------------------------------------------------------------------
CREATE TABLE vet_visit_disease (
    vet_visit_id uuid NOT NULL REFERENCES vet_visit(id) ON DELETE CASCADE,
    disease_id   uuid NOT NULL REFERENCES disease(id) ON DELETE CASCADE,
    PRIMARY KEY (vet_visit_id, disease_id)
);

CREATE INDEX vet_visit_disease_disease_idx ON vet_visit_disease (disease_id);

CREATE TABLE medication_disease (
    medication_id uuid NOT NULL REFERENCES medication(id) ON DELETE CASCADE,
    disease_id    uuid NOT NULL REFERENCES disease(id) ON DELETE CASCADE,
    PRIMARY KEY (medication_id, disease_id)
);

CREATE INDEX medication_disease_disease_idx ON medication_disease (disease_id);

-- Факт приёма или покупка лекарства.
ALTER TABLE event
    ADD COLUMN medication_id uuid NULL REFERENCES medication(id) ON DELETE SET NULL;

CREATE INDEX event_medication_id_idx ON event (medication_id, date_time DESC) WHERE medication_id IS NOT NULL;

-- ---------------------------------------------------------------------------
-- Напоминания визита
-- ---------------------------------------------------------------------------
ALTER TABLE reminder_plan DROP CONSTRAINT reminder_plan_source_chk;
ALTER TABLE reminder_plan ADD CONSTRAINT reminder_plan_source_chk
    CHECK (source IN ('manual', 'medication', 'vaccination', 'vaccination_extra', 'vet_visit'));

CREATE INDEX reminder_plan_source_idx ON reminder_plan (source, source_id) WHERE source_id IS NOT NULL;
