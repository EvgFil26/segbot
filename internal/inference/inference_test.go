package inference

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/EvgFil26/segbot/internal/domain"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		err   error
		code  domain.ErrorCode
		retry bool
	}{
		{status.Error(codes.InvalidArgument, "x"), domain.ErrBadInput, false},
		{status.Error(codes.NotFound, "x"), domain.ErrFileMissing, false},
		{status.Error(codes.ResourceExhausted, "x"), domain.ErrGPUOOM, true},
		{status.Error(codes.Unavailable, "x"), domain.ErrWorkerUnavailable, true},
		{status.Error(codes.DeadlineExceeded, "x"), domain.ErrTimeout, true},
		{fmt.Errorf("wrap: %w", context.DeadlineExceeded), domain.ErrTimeout, true},
		{status.Error(codes.Internal, "x"), domain.ErrInternal, true},
		{errors.New("plain"), domain.ErrInternal, true},
	}
	for _, c := range cases {
		code, retry := Classify(c.err)
		if code != c.code || retry != c.retry {
			t.Errorf("%v: got (%s, %v), want (%s, %v)", c.err, code, retry, c.code, c.retry)
		}
	}
}
