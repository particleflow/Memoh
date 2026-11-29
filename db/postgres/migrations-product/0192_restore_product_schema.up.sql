-- Restore product objects created indirectly by the legacy single-chain bootstrap.
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['bot_delegations', 'computer_admission_gates', 'computer_delivery_entries', 'computer_operations', 'conversation_presence', 'conversation_presence_decisions', 'session_run_abort_controls'] LOOP
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public' AND tablename = t AND policyname = t || '_team_select') THEN
            EXECUTE format('CREATE POLICY %I ON public.%I FOR SELECT USING (team_id = public.memoh_current_team_id())', t || '_team_select', t);
        END IF;
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public' AND tablename = t AND policyname = t || '_team_insert') THEN
            EXECUTE format('CREATE POLICY %I ON public.%I FOR INSERT WITH CHECK (team_id = public.memoh_current_team_id())', t || '_team_insert', t);
        END IF;
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public' AND tablename = t AND policyname = t || '_team_update') THEN
            EXECUTE format('CREATE POLICY %I ON public.%I FOR UPDATE USING (team_id = public.memoh_current_team_id()) WITH CHECK (team_id = public.memoh_current_team_id())', t || '_team_update', t);
        END IF;
        IF NOT EXISTS (SELECT FROM pg_policies WHERE schemaname = 'public' AND tablename = t AND policyname = t || '_team_delete') THEN
            EXECUTE format('CREATE POLICY %I ON public.%I FOR DELETE USING (team_id = public.memoh_current_team_id())', t || '_team_delete', t);
        END IF;
    END LOOP;
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'public.bot_delegations'::regclass AND conname = 'memoh_team_key_d65b7ac556e1') THEN
        ALTER TABLE public.bot_delegations ADD CONSTRAINT memoh_team_key_d65b7ac556e1 UNIQUE (team_id, id);
    END IF;
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'public.computer_delivery_entries'::regclass AND conname = 'computer_delivery_entries_team_id_fkey') THEN
        ALTER TABLE public.computer_delivery_entries ADD CONSTRAINT computer_delivery_entries_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.teams(id) ON DELETE RESTRICT;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'public.session_run_abort_controls'::regclass AND conname = 'session_run_abort_controls_team_id_fkey') THEN
        ALTER TABLE public.session_run_abort_controls ADD CONSTRAINT session_run_abort_controls_team_id_fkey FOREIGN KEY (team_id) REFERENCES public.teams(id) ON DELETE RESTRICT;
    END IF;
END $$;
