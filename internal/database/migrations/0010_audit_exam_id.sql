-- Links audit entries to the exam they were written for, so the exam report
-- matches by id instead of by name. Nullable, no backfill (older rows keep a
-- name fallback) and no foreign key: audit rows must outlive deleted exams.
ALTER TABLE audit_log ADD COLUMN exam_id INTEGER;
CREATE INDEX audit_exam ON audit_log(exam_id);
