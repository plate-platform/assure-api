--
-- PostgreSQL database dump
--

\restrict Tg4XOwTOkmghZjpSNg798pg1Ri5maBO6Biif20YlTBYuajweJhGWLGKVRjhUFNe

-- Dumped from database version 17.6
-- Dumped by pg_dump version 18.4

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: public; Type: SCHEMA; Schema: -; Owner: -
--

CREATE SCHEMA public;


--
-- Name: SCHEMA public; Type: COMMENT; Schema: -; Owner: -
--

COMMENT ON SCHEMA public IS 'standard public schema';


--
-- Name: update_updated_at_column(); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.update_updated_at_column() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.updated_at = NOW();
    RETURN NEW;
END;
$$;


SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: environments; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.environments (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    project_id uuid NOT NULL,
    name character varying(100) NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now()
);


--
-- Name: platform_status; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.platform_status (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    platform_name character varying(255) NOT NULL,
    platform_id character varying(255) NOT NULL,
    overall_status character varying(50) DEFAULT 'pending'::character varying NOT NULL,
    created_by character varying(255),
    gitops_push_status character varying(50) DEFAULT 'pending'::character varying,
    gitops_push_message text,
    gitops_push_at timestamp with time zone,
    argocd_sync_status character varying(50) DEFAULT 'pending'::character varying,
    argocd_sync_message text,
    argocd_sync_at timestamp with time zone,
    argocd_app_name character varying(255),
    crossplane_status character varying(50) DEFAULT 'pending'::character varying,
    crossplane_message text,
    crossplane_ready_at timestamp with time zone,
    cluster_status character varying(50) DEFAULT 'pending'::character varying,
    cluster_message text,
    cluster_endpoint character varying(500),
    cluster_ready_at timestamp with time zone,
    cloud_provider character varying(50),
    region character varying(100),
    cluster_name character varying(255),
    envs jsonb DEFAULT '[]'::jsonb,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now(),
    completed_at timestamp with time zone
);


--
-- Name: TABLE platform_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON TABLE public.platform_status IS 'Tracks the overall status of infrastructure platform provisioning';


--
-- Name: COLUMN platform_status.overall_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status.overall_status IS 'Overall status: pending, in_progress, completed, failed';


--
-- Name: COLUMN platform_status.gitops_push_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status.gitops_push_status IS 'GitOps push status: pending, pushing, completed, failed';


--
-- Name: COLUMN platform_status.argocd_sync_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status.argocd_sync_status IS 'ArgoCD sync status: pending, syncing, synced, failed, unknown';


--
-- Name: COLUMN platform_status.crossplane_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status.crossplane_status IS 'Crossplane status: pending, provisioning, ready, failed';


--
-- Name: COLUMN platform_status.cluster_status; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status.cluster_status IS 'Cluster status: pending, creating, active, failed';


--
-- Name: platform_status_events; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.platform_status_events (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    platform_name character varying(255) NOT NULL,
    event_type character varying(50) NOT NULL,
    status character varying(50) NOT NULL,
    message text,
    details text,
    created_at timestamp with time zone DEFAULT now()
);


--
-- Name: TABLE platform_status_events; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON TABLE public.platform_status_events IS 'Audit log of all events during platform provisioning';


--
-- Name: COLUMN platform_status_events.event_type; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON COLUMN public.platform_status_events.event_type IS 'Event type: gitops_push, argocd_sync, crossplane_update, cluster_status, error';


--
-- Name: projects; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.projects (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    name text NOT NULL,
    url text,
    description text,
    app_context jsonb DEFAULT '{}'::jsonb,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now()
);


--
-- Name: test_cases; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_cases (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    suite_id uuid NOT NULL,
    name character varying(255) NOT NULL,
    description text,
    prompt text,
    generated_code text,
    status character varying(50) DEFAULT 'draft'::character varying NOT NULL,
    priority character varying(20) DEFAULT 'medium'::character varying,
    expected_result text,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now(),
    steps jsonb DEFAULT '[]'::jsonb,
    self_healing_enabled boolean DEFAULT false,
    strict_visual_validation boolean DEFAULT false
);


--
-- Name: test_projects; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_projects (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    name character varying(255) NOT NULL,
    description text,
    base_url character varying(500) NOT NULL,
    framework character varying(50) DEFAULT 'playwright'::character varying NOT NULL,
    language character varying(50) DEFAULT 'typescript'::character varying NOT NULL,
    app_id uuid,
    status character varying(50) DEFAULT 'active'::character varying NOT NULL,
    config jsonb DEFAULT '{}'::jsonb,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now(),
    repository_url text DEFAULT ''::text NOT NULL
);


--
-- Name: test_results; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_results (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    run_id uuid NOT NULL,
    test_case_id uuid NOT NULL,
    status character varying(50) DEFAULT 'pending'::character varying NOT NULL,
    error_message text,
    stack_trace text,
    screenshot_url character varying(500),
    video_url character varying(500),
    duration_ms integer DEFAULT 0,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now()
);


--
-- Name: test_runs; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_runs (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    scenario_id uuid,
    status text DEFAULT 'running'::text,
    steps_executed jsonb DEFAULT '[]'::jsonb,
    error_message text,
    duration_ms integer,
    session_replay text,
    execution_mode text,
    environment text,
    session_id text,
    results jsonb DEFAULT '{}'::jsonb,
    started_at timestamp with time zone DEFAULT now(),
    completed_at timestamp with time zone,
    suite_id uuid,
    project_id uuid,
    token_usage jsonb
);


--
-- Name: TABLE test_runs; Type: COMMENT; Schema: public; Owner: -
--

COMMENT ON TABLE public.test_runs IS 'Test execution records with browser session data';


--
-- Name: test_scenarios; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_scenarios (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    project_id uuid NOT NULL,
    name text NOT NULL,
    description text NOT NULL,
    generated_steps jsonb DEFAULT '[]'::jsonb,
    status text DEFAULT 'draft'::text,
    last_run_at timestamp with time zone,
    test_data jsonb DEFAULT '{}'::jsonb,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now(),
    CONSTRAINT test_scenarios_status_check CHECK ((status = ANY (ARRAY['draft'::text, 'running'::text, 'passed'::text, 'failed'::text])))
);


--
-- Name: test_suites; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.test_suites (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    project_id uuid NOT NULL,
    name character varying(255) NOT NULL,
    description text,
    status character varying(50) DEFAULT 'draft'::character varying NOT NULL,
    test_count integer DEFAULT 0,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now()
);


--
-- Name: variables; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.variables (
    id uuid DEFAULT extensions.uuid_generate_v4() NOT NULL,
    project_id uuid NOT NULL,
    environment_id uuid,
    name character varying(255) NOT NULL,
    value text DEFAULT ''::text,
    var_type character varying(50) DEFAULT 'string'::character varying NOT NULL,
    source character varying(50) DEFAULT 'manual'::character varying,
    required boolean DEFAULT false NOT NULL,
    description text,
    created_at timestamp with time zone DEFAULT now(),
    updated_at timestamp with time zone DEFAULT now()
);


--
-- Name: environments environments_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.environments
    ADD CONSTRAINT environments_pkey PRIMARY KEY (id);


--
-- Name: environments environments_project_id_name_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.environments
    ADD CONSTRAINT environments_project_id_name_key UNIQUE (project_id, name);


--
-- Name: platform_status_events platform_status_events_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.platform_status_events
    ADD CONSTRAINT platform_status_events_pkey PRIMARY KEY (id);


--
-- Name: platform_status platform_status_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.platform_status
    ADD CONSTRAINT platform_status_pkey PRIMARY KEY (id);


--
-- Name: platform_status platform_status_platform_name_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.platform_status
    ADD CONSTRAINT platform_status_platform_name_key UNIQUE (platform_name);


--
-- Name: projects projects_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);


--
-- Name: test_cases test_cases_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_cases
    ADD CONSTRAINT test_cases_pkey PRIMARY KEY (id);


--
-- Name: test_projects test_projects_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_projects
    ADD CONSTRAINT test_projects_pkey PRIMARY KEY (id);


--
-- Name: test_results test_results_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_results
    ADD CONSTRAINT test_results_pkey PRIMARY KEY (id);


--
-- Name: test_runs test_runs_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_runs
    ADD CONSTRAINT test_runs_pkey PRIMARY KEY (id);


--
-- Name: test_scenarios test_scenarios_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_scenarios
    ADD CONSTRAINT test_scenarios_pkey PRIMARY KEY (id);


--
-- Name: test_suites test_suites_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_suites
    ADD CONSTRAINT test_suites_pkey PRIMARY KEY (id);


--
-- Name: variables variables_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.variables
    ADD CONSTRAINT variables_pkey PRIMARY KEY (id);


--
-- Name: variables variables_project_id_name_environment_id_key; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.variables
    ADD CONSTRAINT variables_project_id_name_environment_id_key UNIQUE (project_id, name, environment_id);


--
-- Name: idx_environments_project; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_environments_project ON public.environments USING btree (project_id);


--
-- Name: idx_platform_events_created; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_events_created ON public.platform_status_events USING btree (created_at);


--
-- Name: idx_platform_events_name; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_events_name ON public.platform_status_events USING btree (platform_name);


--
-- Name: idx_platform_events_type; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_events_type ON public.platform_status_events USING btree (event_type);


--
-- Name: idx_platform_status_created; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_status_created ON public.platform_status USING btree (created_at DESC);


--
-- Name: idx_platform_status_name; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_status_name ON public.platform_status USING btree (platform_name);


--
-- Name: idx_platform_status_overall; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_platform_status_overall ON public.platform_status USING btree (overall_status);


--
-- Name: idx_test_cases_suite_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_cases_suite_id ON public.test_cases USING btree (suite_id);


--
-- Name: idx_test_projects_created_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_projects_created_at ON public.test_projects USING btree (created_at DESC);


--
-- Name: idx_test_projects_status; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_projects_status ON public.test_projects USING btree (status);


--
-- Name: idx_test_results_run_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_results_run_id ON public.test_results USING btree (run_id);


--
-- Name: idx_test_results_test_case_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_results_test_case_id ON public.test_results USING btree (test_case_id);


--
-- Name: idx_test_runs_scenario_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_runs_scenario_id ON public.test_runs USING btree (scenario_id);


--
-- Name: idx_test_runs_status; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_runs_status ON public.test_runs USING btree (status);


--
-- Name: idx_test_scenarios_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_scenarios_project_id ON public.test_scenarios USING btree (project_id);


--
-- Name: idx_test_suites_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_test_suites_project_id ON public.test_suites USING btree (project_id);


--
-- Name: idx_variables_env; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_variables_env ON public.variables USING btree (environment_id);


--
-- Name: idx_variables_global_unique; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX idx_variables_global_unique ON public.variables USING btree (project_id, name) WHERE (environment_id IS NULL);


--
-- Name: idx_variables_project; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_variables_project ON public.variables USING btree (project_id);


--
-- Name: platform_status update_platform_status_updated_at; Type: TRIGGER; Schema: public; Owner: -
--

CREATE TRIGGER update_platform_status_updated_at BEFORE UPDATE ON public.platform_status FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();


--
-- Name: test_cases update_test_cases_updated_at; Type: TRIGGER; Schema: public; Owner: -
--

CREATE TRIGGER update_test_cases_updated_at BEFORE UPDATE ON public.test_cases FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();


--
-- Name: test_projects update_test_projects_updated_at; Type: TRIGGER; Schema: public; Owner: -
--

CREATE TRIGGER update_test_projects_updated_at BEFORE UPDATE ON public.test_projects FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();


--
-- Name: test_results update_test_results_updated_at; Type: TRIGGER; Schema: public; Owner: -
--

CREATE TRIGGER update_test_results_updated_at BEFORE UPDATE ON public.test_results FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();


--
-- Name: test_suites update_test_suites_updated_at; Type: TRIGGER; Schema: public; Owner: -
--

CREATE TRIGGER update_test_suites_updated_at BEFORE UPDATE ON public.test_suites FOR EACH ROW EXECUTE FUNCTION public.update_updated_at_column();


--
-- Name: environments environments_project_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.environments
    ADD CONSTRAINT environments_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.test_projects(id) ON DELETE CASCADE;


--
-- Name: platform_status_events fk_platform_status; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.platform_status_events
    ADD CONSTRAINT fk_platform_status FOREIGN KEY (platform_name) REFERENCES public.platform_status(platform_name) ON DELETE CASCADE;


--
-- Name: test_cases test_cases_suite_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_cases
    ADD CONSTRAINT test_cases_suite_id_fkey FOREIGN KEY (suite_id) REFERENCES public.test_suites(id) ON DELETE CASCADE;


--
-- Name: test_results test_results_run_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_results
    ADD CONSTRAINT test_results_run_id_fkey FOREIGN KEY (run_id) REFERENCES public.test_runs(id) ON DELETE CASCADE;


--
-- Name: test_results test_results_test_case_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_results
    ADD CONSTRAINT test_results_test_case_id_fkey FOREIGN KEY (test_case_id) REFERENCES public.test_cases(id) ON DELETE CASCADE;


--
-- Name: test_runs test_runs_project_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_runs
    ADD CONSTRAINT test_runs_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.test_projects(id) ON DELETE CASCADE;


--
-- Name: test_runs test_runs_scenario_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_runs
    ADD CONSTRAINT test_runs_scenario_id_fkey FOREIGN KEY (scenario_id) REFERENCES public.test_scenarios(id) ON DELETE CASCADE;


--
-- Name: test_runs test_runs_suite_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_runs
    ADD CONSTRAINT test_runs_suite_id_fkey FOREIGN KEY (suite_id) REFERENCES public.test_suites(id) ON DELETE SET NULL;


--
-- Name: test_scenarios test_scenarios_project_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_scenarios
    ADD CONSTRAINT test_scenarios_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.test_projects(id) ON DELETE CASCADE;


--
-- Name: test_suites test_suites_project_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.test_suites
    ADD CONSTRAINT test_suites_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.test_projects(id) ON DELETE CASCADE;


--
-- Name: variables variables_environment_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.variables
    ADD CONSTRAINT variables_environment_id_fkey FOREIGN KEY (environment_id) REFERENCES public.environments(id) ON DELETE CASCADE;


--
-- Name: variables variables_project_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.variables
    ADD CONSTRAINT variables_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.test_projects(id) ON DELETE CASCADE;


--
-- Name: environments Allow all for environments; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all for environments" ON public.environments USING (true);


--
-- Name: variables Allow all for variables; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all for variables" ON public.variables USING (true);


--
-- Name: test_cases Allow all operations on test_cases; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all operations on test_cases" ON public.test_cases USING (true) WITH CHECK (true);


--
-- Name: test_projects Allow all operations on test_projects; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all operations on test_projects" ON public.test_projects USING (true) WITH CHECK (true);


--
-- Name: test_results Allow all operations on test_results; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all operations on test_results" ON public.test_results USING (true) WITH CHECK (true);


--
-- Name: test_suites Allow all operations on test_suites; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow all operations on test_suites" ON public.test_suites USING (true) WITH CHECK (true);


--
-- Name: projects Allow public access to projects; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow public access to projects" ON public.projects USING (true) WITH CHECK (true);


--
-- Name: test_runs Allow public access to test_runs; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow public access to test_runs" ON public.test_runs USING (true) WITH CHECK (true);


--
-- Name: test_scenarios Allow public access to test_scenarios; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY "Allow public access to test_scenarios" ON public.test_scenarios USING (true) WITH CHECK (true);


--
-- Name: platform_status allow_all; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY allow_all ON public.platform_status USING (true) WITH CHECK (true);


--
-- Name: platform_status_events allow_all; Type: POLICY; Schema: public; Owner: -
--

CREATE POLICY allow_all ON public.platform_status_events USING (true) WITH CHECK (true);


--
-- Name: environments; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.environments ENABLE ROW LEVEL SECURITY;

--
-- Name: platform_status; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.platform_status ENABLE ROW LEVEL SECURITY;

--
-- Name: platform_status_events; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.platform_status_events ENABLE ROW LEVEL SECURITY;

--
-- Name: projects; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.projects ENABLE ROW LEVEL SECURITY;

--
-- Name: test_cases; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_cases ENABLE ROW LEVEL SECURITY;

--
-- Name: test_projects; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_projects ENABLE ROW LEVEL SECURITY;

--
-- Name: test_results; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_results ENABLE ROW LEVEL SECURITY;

--
-- Name: test_runs; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_runs ENABLE ROW LEVEL SECURITY;

--
-- Name: test_scenarios; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_scenarios ENABLE ROW LEVEL SECURITY;

--
-- Name: test_suites; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.test_suites ENABLE ROW LEVEL SECURITY;

--
-- Name: variables; Type: ROW SECURITY; Schema: public; Owner: -
--

ALTER TABLE public.variables ENABLE ROW LEVEL SECURITY;

--
-- PostgreSQL database dump complete
--

\unrestrict Tg4XOwTOkmghZjpSNg798pg1Ri5maBO6Biif20YlTBYuajweJhGWLGKVRjhUFNe

