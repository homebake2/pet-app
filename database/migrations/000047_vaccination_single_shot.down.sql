-- Возврат к прежней схеме: плановая дата запланированной записи становится
-- next_date предыдущей, а сама запись удаляется. Запланированные без
-- предыдущей превращаются в записи с датой введения, равной плановой.

ALTER TABLE vaccination
    ADD COLUMN next_date    date NULL,
    ADD COLUMN completed_at timestamptz NULL,
    ADD COLUMN completed_on date NULL;

CREATE TEMPORARY TABLE vaccination_merge ON COMMIT DROP AS
SELECT v.id AS planned_id, v.previous_vaccination_id AS done_id, v.scheduled_date, v.reminder_plan_id
FROM vaccination v
JOIN vaccination p ON p.id = v.previous_vaccination_id AND p.deleted_at IS NULL AND p.administered_date IS NOT NULL
WHERE v.administered_date IS NULL AND v.deleted_at IS NULL;

UPDATE reminder_plan r
SET source_id = m.done_id
FROM vaccination_merge m
WHERE r.source IN ('vaccination', 'vaccination_extra') AND r.source_id = m.planned_id;

UPDATE vaccination v
SET next_date = m.scheduled_date, reminder_plan_id = m.reminder_plan_id
FROM vaccination_merge m
WHERE v.id = m.done_id;

DELETE FROM vaccination v USING vaccination_merge m WHERE v.id = m.planned_id;

UPDATE vaccination
SET next_date = scheduled_date, administered_date = scheduled_date
WHERE administered_date IS NULL;

ALTER TABLE vaccination RENAME COLUMN reminder_plan_id TO next_plan_id;
ALTER INDEX IF EXISTS vaccination_reminder_plan_id_idx RENAME TO vaccination_next_plan_id_idx;

ALTER TABLE vaccination
    DROP CONSTRAINT vaccination_date_chk,
    DROP COLUMN scheduled_date,
    DROP COLUMN batch_id,
    DROP COLUMN reminder_snapshot,
    DROP COLUMN completion_key,
    ALTER COLUMN administered_date SET NOT NULL,
    ADD CONSTRAINT vaccination_completed_on_chk
        CHECK ((completed_at IS NULL) = (completed_on IS NULL));
