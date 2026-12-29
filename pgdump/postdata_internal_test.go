package pgdump

import "testing"

func TestClassifyDumpStatement(t *testing.T) {
	cases := []struct {
		sql  string
		want DumpStmtClass
	}{
		// Session settings and pg_dump's own calls.
		{`SET statement_timeout = 0`, StmtNeutral},
		{`SET client_encoding = 'UTF8'`, StmtNeutral},
		{`set search_path = public`, StmtNeutral},
		{`RESET ALL`, StmtNeutral},
		{`SET CONSTRAINTS ALL DEFERRED`, StmtBarrier},
		{`SELECT pg_catalog.set_config('search_path', '', false)`, StmtNeutral},
		{`SELECT pg_catalog.setval('public.events_id_seq', 4242, true)`, StmtNeutral},
		{`SELECT setval('public.s', 1, false)`, StmtNeutral},
		{`SELECT pg_catalog.setval('public.s'::regclass, 1)`, StmtNeutral},
		{`SELECT pg_catalog.setval('public.s', (SELECT max(id) FROM public.t))`, StmtBarrier},
		{`SELECT pg_catalog.setval('public.s', 1, true), count(*) FROM public.t`, StmtBarrier},
		{`SELECT count(*) FROM public.t`, StmtBarrier},
		{`SELECT pg_catalog.lo_create('16404')`, StmtBarrier},
		{`GRANT SELECT ON TABLE public.t TO reader`, StmtNeutral},
		{`REVOKE ALL ON SCHEMA public FROM PUBLIC`, StmtNeutral},
		{`ALTER DEFAULT PRIVILEGES FOR ROLE o IN SCHEMA public GRANT SELECT ON TABLES TO r`, StmtNeutral},

		// Data statements.
		{`INSERT INTO public.t VALUES (1, 'a select b', NULL)`, StmtNeutral},
		{`INSERT INTO public.t (id, "select") VALUES (1, 'on conflict do nothing'), (2, E'it\'s (x)')`, StmtNeutral},
		{`INSERT INTO public.t (id, n) OVERRIDING SYSTEM VALUE VALUES (1, '1.5'::numeric(10,2))`, StmtNeutral},
		{`INSERT INTO public.t VALUES (1, $q$ SELECT 1 $q$)`, StmtNeutral},
		{`INSERT INTO public.t VALUES (1, 'x') RETURNING id`, StmtNeutral},
		{`INSERT INTO public.t VALUES (1, 'x') ON CONFLICT (id) DO NOTHING`, StmtBarrier},
		{`INSERT INTO public.t SELECT * FROM public.u`, StmtBarrier},
		{`INSERT INTO public.t VALUES (nextval('public.s'), 'x')`, StmtBarrier},
		{`INSERT INTO public.t VALUES ((SELECT 1), 'x')`, StmtBarrier},
		{`UPDATE public.t SET x = 1`, StmtBarrier},
		{`DELETE FROM public.t`, StmtBarrier},
		{`TRUNCATE public.t`, StmtBarrier},
		{`CALL public.p()`, StmtBarrier},
		{`DO $$ BEGIN PERFORM 1; END $$`, StmtBarrier},
		{`WITH x AS (SELECT 1) INSERT INTO public.t SELECT * FROM x`, StmtBarrier},
		{`BEGIN`, StmtBarrier},

		// Primary keys run immediately.
		{"ALTER TABLE ONLY public.accounts\n    ADD CONSTRAINT accounts_pkey PRIMARY KEY (id)", StmtPrimaryKey},
		{`ALTER TABLE public.t ADD PRIMARY KEY (a, b)`, StmtPrimaryKey},
		{`ALTER TABLE IF EXISTS ONLY "Sch"."T" ADD CONSTRAINT "pk" PRIMARY KEY (id) USING INDEX TABLESPACE fast`, StmtPrimaryKey},
		{`ALTER TABLE ONLY public.t ADD CONSTRAINT t_pkey PRIMARY KEY USING INDEX t_idx`, StmtDeferred},

		// Post-data.
		{"ALTER TABLE ONLY public.accounts\n    ADD CONSTRAINT accounts_email_key UNIQUE (email)", StmtDeferred},
		{`ALTER TABLE ONLY public.e ADD CONSTRAINT e_fk FOREIGN KEY (a) REFERENCES public.a(id)`, StmtDeferred},
		{`ALTER TABLE ONLY public.e ADD CONSTRAINT e_x EXCLUDE USING gist (r WITH &&)`, StmtDeferred},
		{`ALTER TABLE public.e ADD CONSTRAINT e_chk CHECK ((x > 0)) NOT VALID`, StmtDeferred},
		{`ALTER TABLE ONLY public.e ADD CONSTRAINT "primary key" CHECK (true)`, StmtDeferred},
		{`ALTER TABLE public.e CLUSTER ON e_idx`, StmtDeferred},
		{`ALTER TABLE ONLY public.e REPLICA IDENTITY USING INDEX e_idx`, StmtDeferred},
		{`ALTER TABLE public.e DISABLE TRIGGER e_trg`, StmtDeferred},
		{`ALTER TABLE public.e ENABLE ALWAYS TRIGGER e_trg`, StmtDeferred},
		{`ALTER TABLE public.e ENABLE REPLICA TRIGGER e_trg`, StmtDeferred},
		{`ALTER TABLE public.e DISABLE TRIGGER ALL`, StmtDeferred},
		{`ALTER TABLE public.e DISABLE RULE e_rule`, StmtDeferred},
		{`ALTER TABLE public.e ENABLE ROW LEVEL SECURITY`, StmtDeferred},
		{`CREATE INDEX idx_e_a ON public.e USING btree (a)`, StmtDeferred},
		{`CREATE UNIQUE INDEX idx_e_b ON public.e USING btree (lower(b))`, StmtDeferred},
		{`CREATE INDEX idx_e_v ON public.e USING hnsw (v public.vector_cosine_ops)`, StmtDeferred},
		{`ALTER INDEX public.parent_idx ATTACH PARTITION public.child_idx`, StmtDeferred},
		{`ALTER INDEX public.e_idx ALTER COLUMN 2 SET STATISTICS 1000`, StmtDeferred},
		{`CREATE TRIGGER t BEFORE INSERT ON public.e FOR EACH ROW EXECUTE FUNCTION public.f()`, StmtDeferred},
		{`CREATE CONSTRAINT TRIGGER t AFTER INSERT ON public.e FOR EACH ROW EXECUTE FUNCTION public.f()`, StmtDeferred},
		{`CREATE OR REPLACE TRIGGER t AFTER INSERT ON public.e FOR EACH ROW EXECUTE FUNCTION public.f()`, StmtDeferred},
		{`CREATE RULE r AS ON INSERT TO public.e DO INSTEAD NOTHING`, StmtDeferred},
		{`CREATE POLICY p ON public.e USING (true)`, StmtDeferred},
		{`CREATE STATISTICS public.s (dependencies) ON a, b FROM public.e`, StmtDeferred},
		{`ALTER STATISTICS public.s SET STATISTICS 100`, StmtDeferred},
		{`CREATE PUBLICATION pub FOR ALL TABLES`, StmtDeferred},
		{`ALTER PUBLICATION pub ADD TABLE ONLY public.e`, StmtDeferred},
		{`CREATE SUBSCRIPTION sub CONNECTION 'x' PUBLICATION pub WITH (connect = false)`, StmtDeferred},
		{`CREATE EVENT TRIGGER et ON ddl_command_start EXECUTE FUNCTION public.f()`, StmtDeferred},
		{`ALTER EVENT TRIGGER et DISABLE`, StmtDeferred},
		{`REFRESH MATERIALIZED VIEW public.mv`, StmtDeferred},
		{`COMMENT ON INDEX public.idx_e_a IS 'by a'`, StmtDeferred},
		{`COMMENT ON CONSTRAINT e_fk ON public.e IS 'fk'`, StmtDeferred},
		{`COMMENT ON TRIGGER t ON public.e IS 'x'`, StmtDeferred},
		{`COMMENT ON EVENT TRIGGER et IS 'x'`, StmtDeferred},
		{`COMMENT ON POLICY p ON public.e IS 'x'`, StmtDeferred},
		{`SECURITY LABEL FOR selinux ON EVENT TRIGGER et IS 'x'`, StmtDeferred},

		// Pre-data and everything unknown: barriers (a no-op on an empty queue).
		{`CREATE TABLE public.t (id bigint NOT NULL, note text DEFAULT 'CREATE INDEX')`, StmtBarrier},
		{`CREATE MATERIALIZED VIEW public.mv AS SELECT 1 WITH NO DATA`, StmtBarrier},
		{`CREATE OR REPLACE VIEW public.v AS SELECT 1`, StmtBarrier},
		{`ALTER TABLE ONLY public.t ALTER COLUMN id SET DEFAULT nextval('public.s'::regclass)`, StmtBarrier},
		{`ALTER TABLE ONLY public.p ATTACH PARTITION public.c FOR VALUES IN (1)`, StmtBarrier},
		{`ALTER TABLE public.t ADD COLUMN unique_flag boolean`, StmtBarrier},
		{`ALTER TABLE public.t DROP CONSTRAINT t_key`, StmtBarrier},
		{`ALTER TABLE public.t OWNER TO someone`, StmtBarrier},
		{`DROP INDEX public.idx_e_a`, StmtBarrier},
		{`COMMENT ON TABLE public.t IS 'CREATE INDEX'`, StmtBarrier},
		{`COMMENT ON COLUMN public.t.id IS 'x'`, StmtBarrier},
		{`CREATE FUNCTION public.f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN CREATE INDEX x ON y (z); END $$`, StmtBarrier},
	}
	for _, tc := range cases {
		if got := ClassifyDumpStatement([]byte(tc.sql)); got != tc.want {
			t.Errorf("ClassifyDumpStatement(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
}
