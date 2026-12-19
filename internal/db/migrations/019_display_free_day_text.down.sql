ALTER TABLE settings
    DROP COLUMN IF EXISTS display_free_headline,
    DROP COLUMN IF EXISTS display_free_preopen_headline,
    DROP COLUMN IF EXISTS display_free_note,
    DROP COLUMN IF EXISTS display_free_messages;
