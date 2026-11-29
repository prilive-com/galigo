package sender_test

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/prilive-com/galigo/sender"
)

// Make a client and send one message. The bot token comes from
// TELEGRAM_BOT_TOKEN; use your own chat ID.
func ExampleNew() {
	client, err := sender.New(os.Getenv("TELEGRAM_BOT_TOKEN"),
		sender.WithRateLimit(30, 50),
		sender.WithRetries(3),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	chatID := int64(123456789) // your chat ID
	msg, err := client.SendMessage(context.Background(), sender.SendMessageRequest{
		ChatID: chatID,
		Text:   "Hello, World!",
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(msg.MessageID)
}
