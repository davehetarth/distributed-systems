-- HW8 Step I: shopping cart schema.
--
-- Three tables. The design is driven by four stated requirements:
--   * get a complete cart in under 50 ms
--   * query all carts for one customer
--   * handle concurrent modification of different carts
--   * no orphaned items
--
-- Statements are separated by ";\n\n" rather than ";" alone, because a
-- naive loader that splits on every semicolon breaks on one inside a comment.

CREATE TABLE IF NOT EXISTS products (
    product_id    INT PRIMARY KEY,
    sku           VARCHAR(100) NOT NULL,
    manufacturer  VARCHAR(200) NOT NULL,
    category_id   INT NOT NULL,
    weight        INT NOT NULL,
    some_other_id INT NOT NULL
) ENGINE=InnoDB;

-- Carts. shopping_cart_id is AUTO_INCREMENT because the HW5 OpenAPI spec types
-- it as int32 — not a UUID. That single line is the sharpest contrast with
-- DynamoDB in Step II, which has no central counter to auto-increment from.
--
-- TIMESTAMP(3) gives millisecond precision. The application writes both
-- timestamps rather than using DEFAULT CURRENT_TIMESTAMP, so the value in the
-- 201 response is the value in the table: with two clocks (the app's and
-- MySQL's) a create and an immediate read can disagree by several ms.
CREATE TABLE IF NOT EXISTS shopping_carts (
    shopping_cart_id INT AUTO_INCREMENT PRIMARY KEY,
    customer_id      INT NOT NULL,
    status           VARCHAR(20) NOT NULL DEFAULT 'active',
    created_at       TIMESTAMP(3) NOT NULL,
    updated_at       TIMESTAMP(3) NOT NULL,

    -- Customer history: "all carts for customer X, newest first". Without this
    -- index that query is a full scan plus a filesort; with it, an index range
    -- scan and no sort at all.
    INDEX idx_customer_created (customer_id, created_at DESC)
) ENGINE=InnoDB;

-- Cart items.
--
-- The composite primary key (shopping_cart_id, product_id) is the central
-- decision:
--
--   1. One row per product per cart. Adding the same product twice is an
--      UPDATE, not a duplicate row, so the endpoint is naturally idempotent
--      via INSERT ... ON DUPLICATE KEY UPDATE.
--   2. InnoDB clusters rows by primary key, so every item of one cart is
--      physically adjacent on disk. Reading a 50-item cart is one short range
--      scan rather than 50 scattered lookups — which is what meets the 50 ms
--      requirement.
--
-- ON DELETE CASCADE from the cart satisfies "prevent orphaned data".
-- The FK to products makes "product not found" a real constraint rather than
-- something the application merely promises to check.
CREATE TABLE IF NOT EXISTS cart_items (
    shopping_cart_id INT NOT NULL,
    product_id       INT NOT NULL,
    quantity         INT NOT NULL,

    PRIMARY KEY (shopping_cart_id, product_id),

    CONSTRAINT fk_items_cart
        FOREIGN KEY (shopping_cart_id) REFERENCES shopping_carts(shopping_cart_id)
        ON DELETE CASCADE,

    CONSTRAINT fk_items_product
        FOREIGN KEY (product_id) REFERENCES products(product_id),

    CONSTRAINT chk_quantity CHECK (quantity BETWEEN 1 AND 10000)
) ENGINE=InnoDB;
