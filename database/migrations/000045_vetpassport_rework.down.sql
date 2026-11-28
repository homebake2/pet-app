-- Откат переработки Ветпаспорта. Новые сведения (этапы после первого, связи,
-- история состояний, время и стоимость визита, факты и напоминания визитов)
-- прежней схемой не представимы и теряются; значения кондиции не
-- восстанавливаются.

DELETE FROM file
WHERE (owner_type = 'reminder_plan_file' AND owner_id IN (SELECT id FROM reminder_plan WHERE source = 'vet_visit'))
   OR (owner_type = 'reminder_file' AND owner_id IN (
        SELECT r.id FROM reminder r JOIN reminder_plan p ON p.id = r.plan_id WHERE p.source = 'vet_visit'))
   OR (owner_type = 'event_file' AND owner_id IN (SELECT id FROM event WHERE type = 'vet_visit'));

DELETE FROM reminder_plan WHERE source = 'vet_visit';

DROP INDEX reminder_plan_source_idx;
ALTER TABLE reminder_plan DROP CONSTRAINT reminder_plan_source_chk;
ALTER TABLE reminder_plan ADD CONSTRAINT reminder_plan_source_chk
    CHECK (source IN ('manual', 'medication', 'vaccination', 'vaccination_extra'));

DROP INDEX event_medication_id_idx;
ALTER TABLE event DROP COLUMN medication_id;

DROP TABLE medication_disease;
DROP TABLE vet_visit_disease;

DROP INDEX medication_vet_visit_id_idx;
ALTER TABLE medication
    DROP CONSTRAINT medication_stages_chk,
    DROP CONSTRAINT medication_start_date_chk,
    DROP CONSTRAINT medication_end_date_chk,
    ADD COLUMN frequency_type text    NULL,
    ADD COLUMN weekdays       jsonb   NULL,
    ADD COLUMN interval_days  integer NULL,
    ADD COLUMN times          jsonb   NULL;

UPDATE medication SET frequency_type = 'as_needed' WHERE as_needed;
UPDATE medication
SET frequency_type = stages -> 0 ->> 'frequency_type',
    weekdays       = stages -> 0 -> 'weekdays',
    interval_days  = (stages -> 0 ->> 'interval_days')::integer,
    times          = stages -> 0 -> 'times'
WHERE NOT as_needed;

ALTER TABLE medication
    ALTER COLUMN frequency_type SET NOT NULL,
    DROP COLUMN as_needed,
    DROP COLUMN stages,
    DROP COLUMN finished_on,
    DROP COLUMN reminders_enabled,
    DROP COLUMN vet_visit_id;

DROP INDEX vet_visit_event_id_idx;
DROP INDEX vet_visit_previous_visit_idx;
ALTER TABLE vet_visit DROP CONSTRAINT vet_visit_event_id_fkey;
ALTER TABLE vet_visit
    DROP COLUMN visit_time,
    DROP COLUMN cost,
    DROP COLUMN previous_visit_id,
    DROP COLUMN completed_at,
    DROP COLUMN event_id;

DELETE FROM event WHERE type = 'vet_visit';

DROP TABLE disease_state_change;
ALTER TABLE disease
    DROP CONSTRAINT disease_remission_chk,
    DROP CONSTRAINT disease_resolved_chk;
UPDATE disease SET status = 'active' WHERE status = 'remission';
ALTER TABLE disease
    DROP COLUMN is_chronic,
    DROP COLUMN resolved_date;

ALTER TABLE pet ADD COLUMN body_condition text;
