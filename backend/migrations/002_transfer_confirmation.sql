ALTER TABLE transfer_jobs
ADD COLUMN confirm_native_move INTEGER NOT NULL DEFAULT 0 CHECK (confirm_native_move IN (0, 1));
