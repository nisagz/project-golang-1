CREATE TABLE wallets (
  user_id text PRIMARY KEY,
  balance bigint NOT NULL CHECK (balance >= 0)
);

CREATE TABLE redemptions (
  id            bigserial PRIMARY KEY,
  user_id       text        NOT NULL REFERENCES wallets,
  idem_key      text        NOT NULL,
  points        bigint      NOT NULL CHECK (points > 0),
  balance_after bigint      NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (user_id, idem_key)
);

INSERT INTO wallets (user_id, balance) VALUES ('u1', 500);