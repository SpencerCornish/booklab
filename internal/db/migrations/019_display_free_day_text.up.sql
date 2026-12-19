-- Wording for the door sign's "nothing booked today" screen, editable in
-- Admin -> Displays. The detail line ("Free until 6:00 PM") is generated.
ALTER TABLE settings
    ADD COLUMN display_free_headline TEXT NOT NULL DEFAULT 'OPEN',
    ADD COLUMN display_free_preopen_headline TEXT NOT NULL DEFAULT 'FREE TODAY',
    ADD COLUMN display_free_note TEXT NOT NULL DEFAULT 'Nothing booked today',
    -- One is shown per day, rotating by day of the year. Empty shows none.
    ADD COLUMN display_free_messages TEXT[] NOT NULL DEFAULT ARRAY[
        'Nothing on the books. Come make something.',
        'The whole day is yours.',
        'A blank calendar is a blank canvas.',
        'Quiet day. Perfect for a long session.',
        'Room to spread out today.',
        'Wide open. Bring a project.',
        'No rush today. Take your time.'
    ]::TEXT[];
