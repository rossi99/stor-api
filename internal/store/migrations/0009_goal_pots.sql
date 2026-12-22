-- The payday plan's spending pots are the envelopes, so budgets aren't stored a second time.
DROP TABLE envelopes;

-- The savings pot that funds a goal. One goal per pot, or both would count the same money.
ALTER TABLE goals
    ADD COLUMN bill_id text,
    ADD CONSTRAINT goals_bill_key UNIQUE (household_id, bill_id),
    ADD CONSTRAINT goals_bill_fkey FOREIGN KEY (household_id, bill_id)
        REFERENCES bills (household_id, id) ON DELETE SET NULL (bill_id);
