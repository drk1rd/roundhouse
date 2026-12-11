-- Which client API a request used: chat, embeddings, messages or responses.
ALTER TABLE requests ADD COLUMN endpoint text NOT NULL DEFAULT 'chat';
