// Part III: the same payment verification, as a Lambda invoked directly by SNS.
//
// No queue, no worker pool, no polling loop. AWS invokes this once per message
// and runs as many copies concurrently as it needs. The 3-second delay is
// identical to the ECS processor's; everything around it is gone.
//
// What is also gone: the SQS durability guarantee. If this function errors,
// SNS retries twice and then discards the message. There is no dead-letter
// queue in this path and no redelivery after a visibility timeout.
package main

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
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

// coldStart is true only for the first invocation of a given execution
// environment. Package-level state survives between warm invocations, which is
// exactly what makes a cold start observable from inside the function.
var coldStart = true

func handler(ctx context.Context, event events.SNSEvent) error {
	wasCold := coldStart
	coldStart = false

	for _, record := range event.Records {
		var order Order
		if err := json.Unmarshal([]byte(record.SNS.Message), &order); err != nil {
			log.Printf(`{"msg":"unparseable order","err":%q}`, err.Error())
			// Returning the error would make SNS retry. A malformed message
			// will never parse, so retrying wastes two more invocations.
			continue
		}

		start := time.Now()
		// The same simulated payment verification. No semaphore is needed:
		// each invocation handles one message, and AWS decides how many
		// invocations run at once.
		time.Sleep(3 * time.Second)

		log.Printf(`{"msg":"order completed","order_id":%q,"customer_id":%d,"took_ms":%d,"cold_start":%v}`,
			order.OrderID, order.CustomerID, time.Since(start).Milliseconds(), wasCold)
	}
	return nil
}

func main() {
	lambda.Start(handler)
}
