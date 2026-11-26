-- Доработка «Вакцинаций»: время введения опционально, связанные вакцинации,
-- сведения о вакцине, повтор напоминания, события без времени.

-- Время введения опционально: NULL — время не указано (факт в календаре без
-- времени). Существующие строки сохраняют записанное время.
ALTER TABLE vaccination
    ALTER COLUMN administered_time DROP NOT NULL,
    ALTER COLUMN administered_time DROP DEFAULT;

-- Время напоминания на следующую дату хранится в times[1] настроек
-- напоминания, поэтому отдельный столбец больше не нужен.
ALTER TABLE vaccination DROP COLUMN next_time;

ALTER TABLE vaccination
    ADD COLUMN completed_on              date NULL,
    ADD COLUMN previous_vaccination_id   uuid NULL REFERENCES vaccination(id),
    ADD COLUMN manufacturer              text NULL,
    ADD COLUMN batch_number              text NULL,
    ADD COLUMN batch_expires_on          date NULL,
    ADD COLUMN clinic                    text NULL,
    ADD COLUMN veterinarian              text NULL;

UPDATE vaccination
SET completed_on = (completed_at AT TIME ZONE 'UTC')::date
WHERE completed_at IS NOT NULL;

ALTER TABLE vaccination
    ADD CONSTRAINT vaccination_completed_on_chk
    CHECK ((completed_at IS NULL) = (completed_on IS NULL));

-- Не более одной неудалённой вакцинации-продолжения на каждую вакцинацию.
CREATE UNIQUE INDEX vaccination_previous_vaccination_id_idx
    ON vaccination (previous_vaccination_id)
    WHERE previous_vaccination_id IS NOT NULL AND deleted_at IS NULL;

-- Повтор напоминания на следующую вакцинацию (1, 2 или 3 дня).
ALTER TABLE reminder_plan
    ADD COLUMN repeat_interval_days smallint NULL,
    ADD CONSTRAINT reminder_plan_repeat_interval_chk
    CHECK (repeat_interval_days IS NULL OR repeat_interval_days BETWEEN 1 AND 3);

-- Событие без времени: date_time хранит календарную дату как полночь UTC.
ALTER TABLE event ADD COLUMN has_time boolean NOT NULL DEFAULT true;

-- value.vaccination_at (момент) дополнительных напоминаний заменён на
-- value.vaccination_date (дата следующей вакцинации в поясе настроек).
UPDATE reminder_plan p
SET value = (p.value - 'vaccination_at') || jsonb_build_object(
    'vaccination_date',
    to_char(((p.value->>'vaccination_at')::timestamptz AT TIME ZONE p.tz)::date, 'YYYY-MM-DD')
)
WHERE p.type = 'vaccination'
  AND p.value ? 'vaccination_at';
