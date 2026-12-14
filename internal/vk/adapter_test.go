package vk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	vkapi "github.com/SevereCloud/vksdk/v3/api"

	"github.com/UwUOcha/dairy-303-public/internal/botcore"
)

// Адаптер обязан оставаться отправителем для рассылки — иначе botd не
// соберётся, но узнать об этом лучше здесь.
var _ botcore.Reacher = (*Adapter)(nil)

// Рассыльщику важно различать три исхода: повторить, выключить рассылку и
// просто записать ошибку. Спутать первый с третьим — потерять сообщение,
// спутать второй с первым — долбиться в человека, который закрыл личку.
func TestErrorClassification(t *testing.T) {
	a := &Adapter{}

	tests := []struct {
		name          string
		err           error
		wantRetry     time.Duration
		wantUndeliver bool
	}{
		{name: "успех", err: nil},
		{
			name:      "слишком часто",
			err:       vkErr(vkapi.ErrTooMany),
			wantRetry: time.Second,
		},
		{
			name:      "внутренняя ошибка вконтакте",
			err:       vkErr(vkapi.ErrServer),
			wantRetry: 3 * time.Second,
		},
		{
			name:      "html-страница вместо json от вконтакте",
			err:       errors.New("api: invalid content-type(text/html)"),
			wantRetry: 3 * time.Second,
		},
		{
			name:          "сообщество в чёрном списке",
			err:           vkErr(vkapi.ErrMessagesUserBlocked),
			wantUndeliver: true,
		},
		{
			name:          "писать запрещено",
			err:           vkErr(vkapi.ErrMessagesDenySend),
			wantUndeliver: true,
		},
		{
			name:          "закрытые личные сообщения",
			err:           vkErr(vkapi.ErrMessagesPrivacy),
			wantUndeliver: true,
		},
		{
			// Сообщение длиннее лимита — наша вина, а не адресата: ретраить
			// бессмысленно, но и рассылку человеку выключать не за что.
			name: "сообщение слишком длинное",
			err:  vkErr(vkapi.ErrMessagesTooBig),
		},
		{name: "не от вконтакте", err: errors.New("сеть отвалилась")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wait, ok := a.Retryable(tt.err)
			if ok != (tt.wantRetry > 0) || wait != tt.wantRetry {
				t.Errorf("Retryable = %v, %v; ожидалось %v", wait, ok, tt.wantRetry)
			}
			if got := a.Undeliverable(tt.err); got != tt.wantUndeliver {
				t.Errorf("Undeliverable = %v, ожидалось %v", got, tt.wantUndeliver)
			}
		})
	}
}

func TestNewRejectsEmptyToken(t *testing.T) {
	if _, err := New("", true, nil, nil); err == nil {
		t.Error("пустой ключ доступа принят — бот молча не заработает")
	}
}

// vkErr собирает ошибку так, как её отдаёт vksdk: обёрнутой в контекст вызова.
func vkErr(code vkapi.ErrorType) error {
	return fmt.Errorf("api.DefaultHandler: %w", &vkapi.Error{Code: code, Message: "тест"})
}

func TestLeftChat(t *testing.T) {
	kicked := fmt.Errorf("api.DefaultHandler: %w", &vkapi.Error{
		Code:    vkapi.ErrPermission,
		Message: "Permission to perform this action is denied: the user was kicked out of the conversation",
	})
	if !leftChat(kicked) {
		t.Error("исключение из беседы не распознано — каждое нажатие старой кнопки уйдёт в журнал ошибкой")
	}
	if !leftChat(vkErr(vkapi.ErrMessagesChatUserNoAccess)) {
		t.Error("нет доступа к беседе не распознано")
	}
	if leftChat(vkErr(vkapi.ErrPermission)) {
		t.Error("любой отказ в правах принят за исключение из беседы")
	}
	if leftChat(vkErr(vkapi.ErrMessagesUserBlocked)) {
		t.Error("блокировка человеком принята за исключение из беседы")
	}
}

func TestSnackbarEventData(t *testing.T) {
	var got map[string]string
	if err := json.Unmarshal([]byte(snackbar("привет")), &got); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "show_snackbar" || got["text"] != "привет" {
		t.Errorf("event_data = %v", got)
	}
}

func TestRedactPollErrorHidesKey(t *testing.T) {
	raw := fmt.Errorf("longpoll-bot: %w", &url.Error{
		Op:  "Get",
		URL: "https://lp.vk.ru/whp/12345?act=a_check&key=secret-jwt-token&ts=85088&wait=25",
		Err: context.DeadlineExceeded,
	})
	got := redactPollError(raw)
	if strings.Contains(got, "secret-jwt-token") {
		t.Fatalf("ключ longpoll утёк в журнал: %s", got)
	}
	if !strings.Contains(got, "key=REDACTED") || !strings.Contains(got, "context deadline exceeded") {
		t.Errorf("потерян контекст ошибки: %s", got)
	}
	if !isTransientPollErr(raw) {
		t.Error("DeadlineExceeded должен считаться штатным обрывом опроса")
	}
}
