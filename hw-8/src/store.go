package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// ----------------------------------------------------------------- types

type Cart struct {
	ShoppingCartID int        `json:"shopping_cart_id"`
	CustomerID     int        `json:"customer_id"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Items          []CartItem `json:"items"`
}

type CartItem struct {
	ProductID int `json:"product_id"`
	Quantity  int `json:"quantity"`
}

// Sentinel errors, so handlers can map a cause to a status code without
// inspecting driver-specific error text.
var (
	ErrCartNotFound    = errors.New("shopping cart not found")
	ErrProductNotFound = errors.New("product not found")
)

// Store is the whole persistence surface. Two implementations:
// mysqlStore (Step I) and memStore (the Week 5 in-memory approach), chosen by
// the STORE environment variable so the same image can run either way.
type Store interface {
	CreateCart(ctx context.Context, customerID int) (*Cart, error)
	GetCart(ctx context.Context, cartID int) (*Cart, error)
	AddItem(ctx context.Context, cartID, productID, quantity int) error
	CustomerCarts(ctx context.Context, customerID, limit int) ([]Cart, error)
	Stats() map[string]any
	Close() error
}

// ------------------------------------------------------------ MySQL store

type mysqlStore struct {
	db *sql.DB
	// lockCartFirst controls the transaction's lock order in AddItem. With it
	// false the transaction is the "obvious" one — upsert the item, then
	// update the cart — which deadlocks under concurrency. Keeping both paths
	// in the code makes that measurable rather than theoretical.
	lockCartFirst bool
}

func openMySQL(dsn string, maxOpen, maxIdle int, lockCartFirst bool) (*mysqlStore, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening mysql: %w", err)
	}

	// Pool sizing. The database is the hard limit, not the application:
	// db.t3.micro allows roughly 60-85 connections, and this service
	// autoscales to 4 tasks, so maxOpen must satisfy 4 × maxOpen < ~60.
	db.SetMaxOpenConns(maxOpen)
	// Idle equal to open means a connection is never closed and reopened
	// between requests — establishing one costs a TCP handshake plus MySQL's
	// own authentication round trip.
	db.SetMaxIdleConns(maxIdle)
	// A bounded lifetime lets the pool recover if RDS fails over to a new
	// host: without it, connections to the dead host would be reused forever.
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(2 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connecting to mysql: %w", err)
	}
	return &mysqlStore{db: db, lockCartFirst: lockCartFirst}, nil
}

func (s *mysqlStore) Close() error { return s.db.Close() }

// Stats exposes Go's own pool counters. WaitCount and WaitDuration are the
// only direct evidence of an undersized pool: it shows up as latency, never as
// an error, so without these numbers it is invisible.
func (s *mysqlStore) Stats() map[string]any {
	st := s.db.Stats()
	return map[string]any{
		"store":            "mysql",
		"max_open":         st.MaxOpenConnections,
		"open":             st.OpenConnections,
		"in_use":           st.InUse,
		"idle":             st.Idle,
		"wait_count":       st.WaitCount,
		"wait_duration_ms": st.WaitDuration.Milliseconds(),
		"lock_cart_first":  s.lockCartFirst,
	}
}

func (s *mysqlStore) CreateCart(ctx context.Context, customerID int) (*Cart, error) {
	// The application supplies both timestamps so the value returned in the
	// 201 body is byte-for-byte what a later GET will read back.
	now := time.Now().UTC().Truncate(time.Millisecond)

	res, err := s.db.ExecContext(ctx,
		`INSERT INTO shopping_carts (customer_id, status, created_at, updated_at)
		 VALUES (?, 'active', ?, ?)`,
		customerID, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	return &Cart{
		ShoppingCartID: int(id),
		CustomerID:     customerID,
		Status:         "active",
		CreatedAt:      now,
		UpdatedAt:      now,
		Items:          []CartItem{},
	}, nil
}

// GetCart reads the cart and its items in one query.
//
// LEFT JOIN rather than INNER JOIN so an empty cart still returns a row — with
// an inner join a cart with no items would look like a 404.
//
// There is deliberately no ORDER BY. EXPLAIN shows that sorting by product_id
// here costs "Using temporary; Using filesort"; the rows already arrive in
// primary-key order from the clustered index, and any final ordering is done
// in Go on at most 50 items.
func (s *mysqlStore) GetCart(ctx context.Context, cartID int) (*Cart, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT c.shopping_cart_id, c.customer_id, c.status, c.created_at, c.updated_at,
		        i.product_id, i.quantity
		   FROM shopping_carts c
		   LEFT JOIN cart_items i ON i.shopping_cart_id = c.shopping_cart_id
		  WHERE c.shopping_cart_id = ?`, cartID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cart *Cart
	for rows.Next() {
		var (
			id, customerID        int
			status                string
			createdAt, updatedAt  time.Time
			productID, quantity   sql.NullInt64 // NULL for a cart with no items
		)
		if err := rows.Scan(&id, &customerID, &status, &createdAt, &updatedAt,
			&productID, &quantity); err != nil {
			return nil, err
		}
		if cart == nil {
			cart = &Cart{
				ShoppingCartID: id,
				CustomerID:     customerID,
				Status:         status,
				CreatedAt:      createdAt,
				UpdatedAt:      updatedAt,
				Items:          []CartItem{},
			}
		}
		if productID.Valid {
			cart.Items = append(cart.Items, CartItem{
				ProductID: int(productID.Int64),
				Quantity:  int(quantity.Int64),
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cart == nil {
		return nil, ErrCartNotFound
	}

	sort.Slice(cart.Items, func(a, b int) bool {
		return cart.Items[a].ProductID < cart.Items[b].ProductID
	})
	return cart, nil
}

// AddItem adds or increases one product in one cart, as a single transaction.
//
// The lock order is the interesting part. Two transactions touching the same
// cart must take its row lock in the same order, or they deadlock: the foreign
// key check on insert takes a SHARED lock on the parent cart row, and the
// later UPDATE of updated_at needs an EXCLUSIVE one — so two concurrent adds
// each hold a shared lock and each wait for the other to release it.
//
// SELECT ... FOR UPDATE takes the exclusive lock up front, before any shared
// lock exists, which removes the cycle. Adds to *different* carts lock
// different rows and never wait on each other.
func (s *mysqlStore) AddItem(ctx context.Context, cartID, productID, quantity int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Rollback is a no-op once Commit has succeeded, so this is safe
	// unconditionally and covers every early return.
	defer tx.Rollback()

	if s.lockCartFirst {
		var exists int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM shopping_carts WHERE shopping_cart_id = ? FOR UPDATE`,
			cartID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCartNotFound
		}
		if err != nil {
			return err
		}
	} else {
		// Naive ordering: existence check with no lock. Kept so the deadlock
		// can be measured rather than described.
		var exists int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM shopping_carts WHERE shopping_cart_id = ?`, cartID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCartNotFound
		}
		if err != nil {
			return err
		}
	}

	var productExists int
	err = tx.QueryRowContext(ctx,
		`SELECT 1 FROM products WHERE product_id = ?`, productID).Scan(&productExists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrProductNotFound
	}
	if err != nil {
		return err
	}

	// The upsert the composite primary key makes possible: adding a product
	// already in the cart increases its quantity instead of failing.
	_, err = tx.ExecContext(ctx,
		`INSERT INTO cart_items (shopping_cart_id, product_id, quantity)
		 VALUES (?, ?, ?)
		 ON DUPLICATE KEY UPDATE quantity = quantity + VALUES(quantity)`,
		cartID, productID, quantity)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE shopping_carts SET updated_at = ? WHERE shopping_cart_id = ?`,
		time.Now().UTC().Truncate(time.Millisecond), cartID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (s *mysqlStore) CustomerCarts(ctx context.Context, customerID, limit int) ([]Cart, error) {
	// Uses idx_customer_created. The index is declared DESC, so "newest first"
	// needs no sort at all.
	rows, err := s.db.QueryContext(ctx,
		`SELECT shopping_cart_id, customer_id, status, created_at, updated_at
		   FROM shopping_carts
		  WHERE customer_id = ?
		  ORDER BY created_at DESC
		  LIMIT ?`, customerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	carts := make([]Cart, 0, limit)
	for rows.Next() {
		var c Cart
		if err := rows.Scan(&c.ShoppingCartID, &c.CustomerID, &c.Status,
			&c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.Items = []CartItem{}
		carts = append(carts, c)
	}
	return carts, rows.Err()
}

// IsDeadlock reports whether err is MySQL error 1213, so the handler can
// count deadlocks separately from other failures.
func IsDeadlock(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1213
}

// ------------------------------------------------------- in-memory store

// memStore is the Week 5 approach, kept for the comparison the assignment
// asks for. It is deliberately naive: each task numbers carts from 1, so two
// tasks behind a load balancer hand out the same IDs for different carts.
type memStore struct {
	mu     sync.RWMutex
	nextID int
	carts  map[int]*Cart
}

func newMemStore() *memStore {
	return &memStore{nextID: 1, carts: make(map[int]*Cart)}
}

func (s *memStore) Close() error { return nil }

func (s *memStore) Stats() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return map[string]any{"store": "memory", "carts": len(s.carts)}
}

func (s *memStore) CreateCart(ctx context.Context, customerID int) (*Cart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC().Truncate(time.Millisecond)
	c := &Cart{
		ShoppingCartID: s.nextID,
		CustomerID:     customerID,
		Status:         "active",
		CreatedAt:      now,
		UpdatedAt:      now,
		Items:          []CartItem{},
	}
	s.carts[s.nextID] = c
	s.nextID++

	copy := *c
	return &copy, nil
}

func (s *memStore) GetCart(ctx context.Context, cartID int) (*Cart, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	c, ok := s.carts[cartID]
	if !ok {
		return nil, ErrCartNotFound
	}
	out := *c
	out.Items = append([]CartItem{}, c.Items...)
	return &out, nil
}

func (s *memStore) AddItem(ctx context.Context, cartID, productID, quantity int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.carts[cartID]
	if !ok {
		return ErrCartNotFound
	}
	if productID < 1 || productID > seededProducts {
		return ErrProductNotFound
	}
	for i := range c.Items {
		if c.Items[i].ProductID == productID {
			c.Items[i].Quantity += quantity
			c.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
			return nil
		}
	}
	c.Items = append(c.Items, CartItem{ProductID: productID, Quantity: quantity})
	c.UpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	return nil
}

func (s *memStore) CustomerCarts(ctx context.Context, customerID, limit int) ([]Cart, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Cart, 0, limit)
	for _, c := range s.carts {
		if c.CustomerID == customerID {
			out = append(out, *c)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].CreatedAt.After(out[b].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
