-- The account e-mail address of the Clever Cloud user, kept only to name them in
-- log lines. Empty until the user's next sign-in fills it.
ALTER TABLE users ADD COLUMN email TEXT NOT NULL DEFAULT '';
