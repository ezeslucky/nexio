-- Enable PostgreSQL Row-Level Security (RLS) for multi-tenant workspace and user isolation.
-- Uses session GUCs set per-transaction/connection:
--   app.current_user_id : authenticated user ID
--   app.rls_bypass      : 'on' for trusted system/auth/background-worker scopes

DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'nexio_app') THEN
    CREATE ROLE nexio_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  ELSE
    ALTER ROLE nexio_app NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END
$$;

GRANT USAGE ON SCHEMA public TO nexio_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO nexio_app;
GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO nexio_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO nexio_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO nexio_app;

CREATE OR REPLACE FUNCTION public.nexio_rls_user_id()
RETURNS text
LANGUAGE sql
STABLE
AS $$
  SELECT NULLIF(current_setting('app.current_user_id', true), '');
$$;

CREATE OR REPLACE FUNCTION public.nexio_rls_bypass()
RETURNS boolean
LANGUAGE sql
STABLE
AS $$
  SELECT COALESCE(current_setting('app.rls_bypass', true), '') = 'on';
$$;

CREATE OR REPLACE FUNCTION public.nexio_rls_has_workspace_access(target_workspace_id text)
RETURNS boolean
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
  SELECT
    public.nexio_rls_bypass()
    OR (
      public.nexio_rls_user_id() IS NOT NULL
      AND EXISTS (
        SELECT 1
        FROM public.workspace_members wm
        WHERE wm.workspace_id = target_workspace_id
          AND wm.user_id = public.nexio_rls_user_id()
          AND wm.state IN ('active', 'Accepted')
      )
    );
$$;

DO $$
DECLARE
  tbl text;
  user_tables text[] := ARRAY[
    'user_connected_accounts',
    'user_sessions',
    'auth_sessions',
    'auth_refresh_tokens',
    'user_features',
    'effective_user_quota_states',
    'ai_user_credits',
    'ai_credit_transactions',
    'ai_byok_keys',
    'ai_agents',
    'ai_agent_tasks',
    'ai_skills',
    'ai_mcp_connections',
    'ai_external_mcp_servers',
    'ai_spending_limits',
    'ai_document_change_histories'
  ];
  workspace_tables text[] := ARRAY[
    'workspace_members',
    'workspace_invitations',
    'workspace_pages',
    'workspace_features',
    'doc_grants',
    'effective_workspace_quota_states',
    'workspace_module_settings',
    'workspace_tracker_projects',
    'workspace_tracker_sprints',
    'workspace_tracker_issues',
    'workspace_chat_channels',
    'workspace_office_rooms',
    'workspace_crm_contacts',
    'workspace_crm_deals',
    'workspace_ats_candidates',
    'workspace_calendar_events',
    'ai_policy_controls'
  ];
BEGIN
  IF to_regclass('public.workspaces') IS NOT NULL THEN
    ALTER TABLE public.workspaces ENABLE ROW LEVEL SECURITY;
    ALTER TABLE public.workspaces FORCE ROW LEVEL SECURITY;
    DROP POLICY IF EXISTS nexio_workspaces_rls ON public.workspaces;
    CREATE POLICY nexio_workspaces_rls ON public.workspaces
      USING (public.nexio_rls_has_workspace_access(id))
      WITH CHECK (public.nexio_rls_bypass() OR public.nexio_rls_user_id() IS NOT NULL);
  END IF;

  FOREACH tbl IN ARRAY user_tables LOOP
    IF to_regclass('public.' || tbl) IS NOT NULL THEN
      EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', tbl);
      EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', tbl);
      EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', 'nexio_' || tbl || '_rls', tbl);
      EXECUTE format(
        'CREATE POLICY %I ON public.%I USING (public.nexio_rls_bypass() OR user_id = public.nexio_rls_user_id()) WITH CHECK (public.nexio_rls_bypass() OR user_id = public.nexio_rls_user_id())',
        'nexio_' || tbl || '_rls',
        tbl
      );
    END IF;
  END LOOP;

  FOREACH tbl IN ARRAY workspace_tables LOOP
    IF to_regclass('public.' || tbl) IS NOT NULL THEN
      EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', tbl);
      EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', tbl);
      EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', 'nexio_' || tbl || '_rls', tbl);
      EXECUTE format(
        'CREATE POLICY %I ON public.%I USING (public.nexio_rls_has_workspace_access(workspace_id)) WITH CHECK (public.nexio_rls_has_workspace_access(workspace_id))',
        'nexio_' || tbl || '_rls',
        tbl
      );
    END IF;
  END LOOP;
END
$$;
