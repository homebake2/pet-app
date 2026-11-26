UPDATE reminder_plan p
SET value = (p.value - 'vaccination_date') || jsonb_build_object(
    'vaccination_at',
    to_char(((p.value->>'vaccination_date')::date::timestamp AT TIME ZONE p.tz) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
)
WHERE p.type = 'vaccination'
  AND p.value ? 'vaccination_date';

ALTER TABLE event DROP COLUMN has_time;

ALTER TABLE reminder_plan
    DROP CONSTRAINT reminder_plan_repeat_interval_chk,
    DROP COLUMN repeat_interval_days;

DROP INDEX vaccination_previous_vaccination_id_idx;
ALTER TABLE vaccination DROP CONSTRAINT vaccination_completed_on_chk;
ALTER TABLE vaccination
    DROP COLUMN veterinarian,
    DROP COLUMN clinic,
    DROP COLUMN batch_expires_on,
    DROP COLUMN batch_number,
    DROP COLUMN manufacturer,
    DROP COLUMN previous_vaccination_id,
    DROP COLUMN completed_on;

ALTER TABLE vaccination ADD COLUMN next_time time NULL;
UPDATE vaccination v
SET next_time = p.times[1]::time
FROM reminder_plan p
WHERE p.id = v.next_plan_id AND v.next_date IS NOT NULL;

UPDATE vaccination SET administered_time = '00:00' WHERE administered_time IS NULL;
ALTER TABLE vaccination
    ALTER COLUMN administered_time SET DEFAULT '00:00',
    ALTER COLUMN administered_time SET NOT NULL;
