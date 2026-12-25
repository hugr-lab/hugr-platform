package initjob

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestRunWebhook(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	noCA := errors.New(`Internal error occurred: failed calling webhook "vhugrnodegroup.platform.hugr.io": ` +
		`tls: failed to verify certificate: x509: certificate signed by unknown authority`)
	answers := func(errs ...error) (func(context.Context) error, *int) {
		n := 0
		return func(context.Context) error {
			err := errs[min(n, len(errs)-1)]
			n++
			return err
		}, &n
	}
	// the CA comes at the third look; the webhook allows the group
	try, n := answers(noCA, noCA, nil)
	if err := RunWebhook(context.Background(), try, time.Millisecond, log); err != nil || *n != 3 {
		t.Errorf("the CA written late: %v after %d", err, *n)
	}
	// the webhook's own refusal is an answer
	try, n = answers(noCA, errors.New(`admission webhook "vhugrnodegroup.platform.hugr.io" denied the request: no size probe`))
	if err := RunWebhook(context.Background(), try, time.Millisecond, log); err != nil || *n != 2 {
		t.Errorf("the webhook's refusal: %v after %d", err, *n)
	}
	// it never comes: the last answer is said
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	try, _ = answers(noCA)
	if err := RunWebhook(ctx, try, time.Millisecond, log); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Errorf("no CA at all: %v", err)
	}
}
