/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package scoped

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type memoryExporter struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (e *memoryExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.spans = append(e.spans, spans...)
	return nil
}

func (e *memoryExporter) Shutdown(_ context.Context) error {
	return nil
}

func (e *memoryExporter) recorded() []sdktrace.ReadOnlySpan {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]sdktrace.ReadOnlySpan, len(e.spans))
	copy(out, e.spans)
	return out
}

func setupTestTracer(t *testing.T) *memoryExporter {
	t.Helper()
	exporter := &memoryExporter{}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})
	return exporter
}

func TestStartEndSpan(t *testing.T) {
	exporter := setupTestTracer(t)

	ctx, parent := StartSpan(context.Background(), "parent",
		WithTracer("k8s.io/kops/pkg/scoped/test"),
		WithAttributes(attribute.String("component", "unit-test")),
		WithSpanKind(trace.SpanKindClient),
	)
	_, child := StartSpan(ctx, "child")
	child.SetAttributes(attribute.Int("attempt", 1))
	EndSpan(child, nil)
	EndSpan(parent, nil)

	spans := exporter.recorded()
	if len(spans) != 2 {
		t.Fatalf("recorded %d spans, want 2", len(spans))
	}

	childSpan := spans[0]
	parentSpan := spans[1]

	if childSpan.Name() != "child" {
		t.Errorf("child span name = %q, want %q", childSpan.Name(), "child")
	}
	if childSpan.Parent().SpanID() != parentSpan.SpanContext().SpanID() {
		t.Errorf("child parent span ID = %s, want %s", childSpan.Parent().SpanID(), parentSpan.SpanContext().SpanID())
	}
	if parentSpan.Name() != "parent" {
		t.Errorf("parent span name = %q, want %q", parentSpan.Name(), "parent")
	}
	if parentSpan.InstrumentationScope().Name != "k8s.io/kops/pkg/scoped/test" {
		t.Errorf("instrumentation scope = %q, want %q", parentSpan.InstrumentationScope().Name, "k8s.io/kops/pkg/scoped/test")
	}
	if parentSpan.SpanKind() != trace.SpanKindClient {
		t.Errorf("span kind = %v, want %v", parentSpan.SpanKind(), trace.SpanKindClient)
	}
	if parentSpan.Status().Code != codes.Unset {
		t.Errorf("parent status = %v, want Unset", parentSpan.Status().Code)
	}
}

func TestEndSpanRecordsError(t *testing.T) {
	exporter := setupTestTracer(t)

	wantErr := errors.New("boom")
	run := func() (retErr error) {
		_, span := StartSpan(context.Background(), "failing")
		defer EndSpan(span, &retErr)
		return wantErr
	}

	if err := run(); !errors.Is(err, wantErr) {
		t.Fatalf("run() = %v, want %v", err, wantErr)
	}

	spans := exporter.recorded()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Errorf("status code = %v, want Error", spans[0].Status().Code)
	}
	if spans[0].Status().Description != wantErr.Error() {
		t.Errorf("status description = %q, want %q", spans[0].Status().Description, wantErr.Error())
	}
	if len(spans[0].Events()) == 0 {
		t.Errorf("expected error event to be recorded on span")
	}
}

func TestStartSpanWithTimeout(t *testing.T) {
	setupTestTracer(t)

	t.Run("cancels context on EndSpan", func(t *testing.T) {
		ctx, span := StartSpan(context.Background(), "bounded", WithTimeout(time.Minute))
		if _, ok := ctx.Deadline(); !ok {
			t.Fatalf("expected deadline on context")
		}
		if ctx.Err() != nil {
			t.Fatalf("expected active context before EndSpan, got %v", ctx.Err())
		}
		EndSpan(span, nil)
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Errorf("ctx.Err() after EndSpan = %v, want context.Canceled", ctx.Err())
		}
	})

	t.Run("expires when timeout elapses", func(t *testing.T) {
		ctx, span := StartSpan(context.Background(), "short", WithTimeout(10*time.Millisecond))
		defer EndSpan(span, nil)

		<-ctx.Done()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Errorf("ctx.Err() = %v, want context.DeadlineExceeded", ctx.Err())
		}
	})
}

func TestNilSafe(t *testing.T) {
	EndSpan(nil, nil)
	err := errors.New("ignored")
	EndSpan(nil, &err)

	var s *Span
	s.SetAttributes(attribute.String("k", "v"))
	s.RecordError(err)
}
