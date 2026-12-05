-- ChaosArena v1-album-store schema.
--
-- Statements are separated by ";\n\n" so the loader can split on that rather
-- than on every semicolon (a semicolon inside a comment would break it).

-- Albums.
--
-- album_id is a client-supplied UUID string, not AUTO_INCREMENT: PUT
-- /albums/{id} must be idempotent, so the client owns the identifier and the
-- primary key enforces that calling twice cannot create two rows.
--
-- seq_counter is the per-album photo sequence. It lives HERE rather than
-- being derived from the photos table, because deriving it
-- (SELECT MAX(seq) ... then INSERT) is a read-modify-write and two concurrent
-- uploads to one album would both read the same value and both write seq=N+1.
-- As a column it can be incremented atomically in a single statement.
CREATE TABLE IF NOT EXISTS albums (
    album_id    VARCHAR(64) PRIMARY KEY,
    title       TEXT NOT NULL,
    description TEXT NOT NULL,
    owner       VARCHAR(255) NOT NULL,
    seq_counter INT NOT NULL DEFAULT 0,
    created_at  TIMESTAMP(3) NOT NULL,
    updated_at  TIMESTAMP(3) NOT NULL
) ENGINE=InnoDB;

-- Photos.
--
-- PRIMARY KEY (album_id, photo_id) rather than photo_id alone: InnoDB stores
-- rows in primary-key order, so every photo of one album sits physically
-- together and "list an album's photos" is one short range scan. Every lookup
-- in this API is already scoped by album_id, so nothing needs photo_id alone.
--
-- status is the lifecycle: processing -> completed, or -> failed.
-- url is NULL until the upload finishes.
--
-- No foreign key to albums. A photo upload to an album that does not exist
-- still has to work (ChaosArena uploads before creating in some orderings),
-- and the FK's shared lock on the parent row is exactly what creates deadlocks
-- between concurrent inserts and the counter UPDATE.
CREATE TABLE IF NOT EXISTS photos (
    album_id   VARCHAR(64) NOT NULL,
    photo_id   VARCHAR(64) NOT NULL,
    seq        INT NOT NULL,
    status     VARCHAR(16) NOT NULL DEFAULT 'processing',
    url        TEXT,
    s3_key     VARCHAR(512),
    size_bytes BIGINT,
    created_at TIMESTAMP(3) NOT NULL,
    updated_at TIMESTAMP(3) NOT NULL,

    PRIMARY KEY (album_id, photo_id),

    -- Guarantees seq is unique within an album even if the counter logic were
    -- ever wrong: the database refuses the duplicate rather than silently
    -- storing two photos with the same seq. S10 checks this directly.
    UNIQUE KEY uq_album_seq (album_id, seq)
) ENGINE=InnoDB;
