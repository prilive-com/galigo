package galigo_test

import (
	"context"
	"log"
	"os"
	"os/signal"

	"github.com/prilive-com/galigo"
)

// A polling echo bot: it answers each text message with the same text. It
// reads the bot token from TELEGRAM_BOT_TOKEN and stops on Ctrl+C.
func Example() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	bot, err := galigo.New(os.Getenv("TELEGRAM_BOT_TOKEN"),
		galigo.WithPolling(30, 100),
		galigo.WithRetries(5),
		// 0 = retry without a limit. With the default (10), polling stops
		// by itself after 10 errors in a row.
		galigo.WithPollingMaxErrors(0),
	)
	if err != nil {
		log.Fatal(err)
	}
	defer bot.Close()

	if err := bot.Start(ctx); err != nil {
		log.Fatal(err)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case update := <-bot.Updates():
			if update.Message == nil {
				continue
			}
			if _, err := bot.SendMessage(ctx, update.Message.Chat.ID, "Echo: "+update.Message.Text); err != nil {
				log.Print(err)
			}
		}
	}
}
