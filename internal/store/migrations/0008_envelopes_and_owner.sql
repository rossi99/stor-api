-- A monthly budget for one spending category on one ledger; spending is matched on transactions.category.
CREATE TABLE envelopes (
    household_id uuid NOT NULL REFERENCES households (id) ON DELETE CASCADE,
    ledger_slot  smallint NOT NULL CHECK (ledger_slot BETWEEN 0 AND 4),
    name         text NOT NULL,
    budget_pence bigint NOT NULL CHECK (budget_pence > 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (household_id, ledger_slot, name)
);

-- The owner invites people, sets the household size, and is the payday hub. It is stored rather than
-- read as slot 1, so someone who later joins into a departed owner's seat doesn't become the owner.
ALTER TABLE households ADD COLUMN owner_slot smallint NOT NULL DEFAULT 1 CHECK (owner_slot BETWEEN 1 AND 4);
UPDATE households h SET owner_slot = m.slot
FROM (SELECT household_id, min(slot) AS slot FROM members WHERE user_id IS NOT NULL GROUP BY household_id) m
WHERE m.household_id = h.id;
