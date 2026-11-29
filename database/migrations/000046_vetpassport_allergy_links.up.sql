-- Связи аллергий с визитами («по поводу чего визит») и лекарствами («от чего
-- принимаем»). Устроены так же, как связи с болезнями.
CREATE TABLE vet_visit_allergy (
    vet_visit_id uuid NOT NULL REFERENCES vet_visit(id) ON DELETE CASCADE,
    allergy_id   uuid NOT NULL REFERENCES allergy(id) ON DELETE CASCADE,
    PRIMARY KEY (vet_visit_id, allergy_id)
);

CREATE INDEX vet_visit_allergy_allergy_idx ON vet_visit_allergy (allergy_id);

CREATE TABLE medication_allergy (
    medication_id uuid NOT NULL REFERENCES medication(id) ON DELETE CASCADE,
    allergy_id    uuid NOT NULL REFERENCES allergy(id) ON DELETE CASCADE,
    PRIMARY KEY (medication_id, allergy_id)
);

CREATE INDEX medication_allergy_allergy_idx ON medication_allergy (allergy_id);
