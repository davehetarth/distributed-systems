// Order processor: drains the SQS queue and verifies payment in the background.
//
// The receiver answers the customer in milliseconds; this is where the 3-second
// payment verification actually happens. The customer never waits for it, but
// the work does not disappear — it moves here, which is why the queue can grow
// faster than it drains (Phase 4) and why worker count matters (Phase 5).
//
// Loop: ReceiveMessage (long poll, up to 10 at a time) -> handle each in its
// own goroutine -> delete on success -> repeat.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

type Item struct {
	SKU      string  `json:"sku"`
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
}

type Order struct {
	OrderID    string    `json:"order_id"`
	CustomerID int       `json:"customer_id"`
	Status     string    `json:"status"`
	Items      []Item    `json:"items"`
	CreatedAt  time.Time `json:"created_at"`
}

// snsEnvelope is the wrapper SNS puts around a message when it delivers to SQS.
// The order JSON arrives as a string inside the "Message" field, so it has to
// be unmarshalled twice.
type snsEnvelope struct {
	Type      string `json:"Type"`
	MessageId string `json:"MessageId"`
	TopicArn  string `json:"TopicArn"`
	Message   string `json:"Message"`
	Timestamp string `json:"Timestamp"`
}

// --------------------------------------------------- the payment bottleneck

// workerSlots bounds how many payments run concurrently — the same counting
// semaphore the receiver uses, and for the same reason: the assignment says to
// spawn a goroutine per message, but an UNBOUNDED spawn would defeat the
// simulation entirely. Ten messages would sleep in parallel and appear to
// process in 3 seconds, so there would be no bottleneck to measure.
//
// Capacity is WORKER_COUNT, which is the Phase 5 variable:
//
//	  1 worker  -> 0.33 orders/s      20 workers -> 6.67 orders/s
//	  5 workers -> 1.67 orders/s     100 workers -> 33.3 orders/s
//
// Sustaining 60 orders/s therefore needs 180 workers.
var workerSlots chan struct{}

var paymentDelay = 3 * time.Second

var (
	processed atomic.Int64
	failed    atomic.Int64
	inFlight  atomic.Int64
)

// verifyPayment blocks until a worker slot is free, then takes paymentDelay.
func verifyPayment(ctx context.Context) error {
	select {
	case workerSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-workerSlots }()

	inFlight.Add(1)
	defer inFlight.Add(-1)

	select {
	case <-time.After(paymentDelay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ------------------------------------------------------------- the handler

// handleMessage verifies one order's payment and deletes the message.
//
// The message is deleted ONLY after successful processing. If this process
// dies mid-payment, the visibility timeout expires and SQS redelivers the
// message to another worker — which is the durability guarantee that Lambda
// (Part III) gives up.
func handleMessage(ctx context.Context, client *sqs.Client, queueURL string, msg types.Message) {
	var order Order

	// SNS wraps the payload; a raw-delivery subscription would not. Try the
	// envelope first and fall back to a bare order so both work.
	var env snsEnvelope
	if err := json.Unmarshal([]byte(*msg.Body), &env); err == nil && env.Message != "" {
		if err := json.Unmarshal([]byte(env.Message), &order); err != nil {
			log.Printf(`{"msg":"unparseable order inside SNS envelope","err":%q}`, err.Error())
			failed.Add(1)
			return
		}
	} else if err := json.Unmarshal([]byte(*msg.Body), &order); err != nil {
		log.Printf(`{"msg":"unparseable message body","err":%q}`, err.Error())
		failed.Add(1)
		return
	}

	start := time.Now()
	if err := verifyPayment(ctx); err != nil {
		// Shutting down. Leave the message on the queue: not deleting it is
		// what makes redelivery happen.
		log.Printf(`{"msg":"payment abandoned","order_id":%q,"err":%q}`,
			order.OrderID, err.Error())
		return
	}

	_, err := client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
		QueueUrl:      &queueURL,
		ReceiptHandle: msg.ReceiptHandle,
	})
	if err != nil {
		// Processing succeeded but the delete failed, so SQS will redeliver
		// and the payment will run twice. At-least-once delivery: real systems
		// need an idempotency key on the order to make the repeat harmless.
		log.Printf(`{"msg":"delete failed, message will redeliver","order_id":%q,"err":%q}`,
			order.OrderID, err.Error())
		failed.Add(1)
		return
	}

	n := processed.Add(1)
	log.Printf(`{"msg":"order completed","order_id":%q,"customer_id":%d,"took_ms":%d,"total_processed":%d}`,
		order.OrderID, order.CustomerID, time.Since(start).Milliseconds(), n)
}

// ------------------------------------------------------------------- main

func main() {
	log.SetFlags(0)

	workers := envInt("WORKER_COUNT", 1)
	workerSlots = make(chan struct{}, workers)

	queueURL := os.Getenv("SQS_QUEUE_URL")
	if queueURL == "" {
		log.Fatal("SQS_QUEUE_URL is required")
	}

	cfg, err := config.LoadDefaultConfig(context.Background())
	if err != nil {
		log.Fatalf("loading AWS config: %v", err)
	}
	client := sqs.NewFromConfig(cfg)

	// On SIGTERM, stop receiving but let in-flight payments finish. Anything
	// not yet deleted goes back on the queue after the visibility timeout.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	log.Printf(`{"msg":"processor started","workers":%d,"theoretical_rate_per_s":%.2f}`,
		workers, float64(workers)/paymentDelay.Seconds())

	// Report progress on a timer so queue drain can be watched from the logs
	// as well as from CloudWatch.
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				log.Printf(`{"msg":"stats","processed":%d,"failed":%d,"in_flight":%d,"workers":%d}`,
					processed.Load(), failed.Load(), inFlight.Load(), workers)
			case <-ctx.Done():
				return
			}
		}
	}()

	var wg sync.WaitGroup

	for ctx.Err() == nil {
		select {
		case workerSlots <- struct{}{}:
		case <-ctx.Done():
		}
		<-workerSlots
		out, err := client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl: &queueURL,
			// Up to 10 per call — the SQS maximum.
			MaxNumberOfMessages: 10,
			// Long polling: wait up to 20 s for a message rather than
			// returning empty immediately. Fewer empty receives, lower cost,
			// and lower latency than polling on a timer.
			WaitTimeSeconds: 20,
			// How long a received message stays hidden from other consumers.
			// Must exceed the processing time or the message is redelivered
			// while still being worked on — and the payment runs twice.
			VisibilityTimeout: 30,
			AttributeNames:    []types.QueueAttributeName{"ApproximateReceiveCount"},
		})
		if err != nil {
			if ctx.Err() != nil {
				break // shutting down
			}
			log.Printf(`{"msg":"receive failed","err":%q}`, err.Error())
			time.Sleep(time.Second) // don't spin on a persistent error
			continue
		}

		for _, msg := range out.Messages {
			wg.Add(1)
			go func(m types.Message) {
				defer wg.Done()
				handleMessage(ctx, client, queueURL, m)
			}(msg)
		}
	}

	log.Printf(`{"msg":"draining","in_flight":%d}`, inFlight.Load())
	wg.Wait()
	log.Printf(`{"msg":"stopped","processed":%d,"failed":%d}`, processed.Load(), failed.Load())
}

func envInt(name string, fallback int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
		log.Printf(`{"msg":"ignoring invalid %s","value":%q}`, name, v)
	}
	return fallback
}
