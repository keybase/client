package service

import (
	"github.com/keybase/client/go/protocol/gregor1"
)

func gregorItem(category, body string) gregor1.Item {
	return gregor1.Item{Category_: gregor1.Category(category), Body_: gregor1.Body(body)}
}
