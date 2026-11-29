-- Одна запись — одна прививка: запланированная (administered_date IS NULL) либо
-- сделанная. Следующая прививка — отдельная запланированная запись, а не дата
-- в сделанной.

ALTER TABLE vaccination
    ADD COLUMN scheduled_date    date NULL,
    ADD COLUMN batch_id          uuid NULL,
    ADD COLUMN reminder_snapshot jsonb NULL,
    -- Idempotency-Key запроса создания, который отметил эту запланированную
    -- запись (planned_id): собственный ключ создания записи сохраняется.
    ADD COLUMN completion_key    text NULL,
    ALTER COLUMN administered_date DROP NOT NULL;

ALTER TABLE vaccination RENAME COLUMN next_plan_id TO reminder_plan_id;
ALTER INDEX IF EXISTS vaccination_next_plan_id_idx RENAME TO vaccination_reminder_plan_id_idx;

-- Запись с датой следующей вакцинации разделяется на сделанную и
-- запланированную; напоминания переходят к запланированной. Если у записи уже
-- есть продолжение, запланированная остаётся вне цепочки (на запись допустима
-- одна следующая).
CREATE TEMPORARY TABLE vaccination_split ON COMMIT DROP AS
SELECT v.id AS old_id,
       gen_random_uuid() AS new_id,
       EXISTS (SELECT 1 FROM vaccination s
               WHERE s.previous_vaccination_id = v.id AND s.deleted_at IS NULL) AS has_successor
FROM vaccination v
WHERE v.next_date IS NOT NULL AND v.deleted_at IS NULL;

INSERT INTO vaccination (id, pet_id, name, scheduled_date, previous_vaccination_id, reminder_plan_id, user_id, created_at)
SELECT s.new_id, v.pet_id, v.name, v.next_date,
       CASE WHEN s.has_successor THEN NULL ELSE v.id END,
       v.reminder_plan_id, v.user_id, v.created_at
FROM vaccination_split s
JOIN vaccination v ON v.id = s.old_id;

UPDATE reminder_plan p
SET source_id = s.new_id
FROM vaccination_split s
WHERE p.source IN ('vaccination', 'vaccination_extra') AND p.source_id = s.old_id;

UPDATE vaccination v
SET reminder_plan_id = NULL
FROM vaccination_split s
WHERE v.id = s.old_id;

-- Прививка отмечена выполненной, а новую запись не завели: само выполнение
-- сохраняется отдельной сделанной записью, иначе оно пропало бы из Ветпаспорта.
INSERT INTO vaccination (pet_id, name, administered_date, previous_vaccination_id, user_id, created_at)
SELECT v.pet_id, v.name, v.completed_on, v.id, v.user_id, v.completed_at
FROM vaccination v
WHERE v.completed_on IS NOT NULL
  AND v.deleted_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM vaccination s
                  WHERE s.previous_vaccination_id = v.id AND s.deleted_at IS NULL);

-- Удалённые записи без даты введения невозможны, поэтому ограничение
-- выполняется для всех строк.
ALTER TABLE vaccination
    DROP CONSTRAINT vaccination_completed_on_chk,
    DROP COLUMN next_date,
    DROP COLUMN completed_at,
    DROP COLUMN completed_on,
    ADD CONSTRAINT vaccination_date_chk
        CHECK (administered_date IS NOT NULL OR scheduled_date IS NOT NULL);
