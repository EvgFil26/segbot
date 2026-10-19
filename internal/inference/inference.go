// Package inference — клиент воркера сегментации и классификация его ошибок.
package inference

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/domain"
)

// ServiceName — имя сервиса для grpc.health.v1.
const ServiceName = "segmentation.v1.SegmentationService"

// Client — то, что dispatcher вызывает у воркера.
type Client interface {
	Segment(ctx context.Context, req *segv1.SegmentRequest) (*segv1.SegmentResponse, error)
}

// GRPC — клиент воркера поверх gRPC.
type GRPC struct {
	conn   *grpc.ClientConn
	seg    segv1.SegmentationServiceClient
	health healthpb.HealthClient
}

// Dial создаёт клиент. Соединение устанавливается лениво, при первом вызове.
func Dial(addr string, opts ...grpc.DialOption) (*GRPC, error) {
	opts = append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial worker %s: %w", addr, err)
	}
	return &GRPC{
		conn:   conn,
		seg:    segv1.NewSegmentationServiceClient(conn),
		health: healthpb.NewHealthClient(conn),
	}, nil
}

// Segment реализует Client.
func (c *GRPC) Segment(ctx context.Context, req *segv1.SegmentRequest) (*segv1.SegmentResponse, error) {
	return c.seg.Segment(ctx, req)
}

// Ready проверяет, что воркер загрузил модель (для /readyz).
func (c *GRPC) Ready(ctx context.Context) error {
	resp, err := c.health.Check(ctx, &healthpb.HealthCheckRequest{Service: ServiceName})
	if err != nil {
		return err
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("worker status %s", resp.GetStatus())
	}
	return nil
}

// Close закрывает соединение.
func (c *GRPC) Close() error { return c.conn.Close() }

// Classify сопоставляет ошибку воркера коду задачи и решает, стоит ли повторять
// (таблица «Коды ошибок воркера» в SPEC).
func Classify(err error) (code domain.ErrorCode, retry bool) {
	if errors.Is(err, context.DeadlineExceeded) {
		return domain.ErrTimeout, true
	}
	switch status.Code(err) {
	case codes.InvalidArgument:
		return domain.ErrBadInput, false
	case codes.NotFound:
		return domain.ErrFileMissing, false
	case codes.ResourceExhausted:
		return domain.ErrGPUOOM, true
	case codes.Unavailable:
		return domain.ErrWorkerUnavailable, true
	case codes.DeadlineExceeded:
		return domain.ErrTimeout, true
	default:
		return domain.ErrInternal, true
	}
}
