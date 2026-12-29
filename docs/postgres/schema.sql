-- Apply once as the schema owner. Use a separate database per ATE cluster.
CREATE TABLE sandbox_mapping (
    atespace text NOT NULL,
    sandbox_id uuid NOT NULL,
    actor_name text NOT NULL CHECK (actor_name ~ '^(off|web)-pg-[0-9a-f]{32}$'),
    actor_uid text CHECK (actor_uid <> ''),
    labels jsonb NOT NULL CHECK (jsonb_typeof(labels) = 'object'),
    has_stopped boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (atespace, sandbox_id),
    UNIQUE (atespace, actor_name)
);

CREATE INDEX sandbox_mapping_labels ON sandbox_mapping USING gin (labels jsonb_path_ops);
