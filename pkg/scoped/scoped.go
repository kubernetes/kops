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

// Package scoped provides lightweight OpenTelemetry span helpers with optional
// context timeouts and automatic error recording.
//
// Typical usage:
//
//	func doWork(ctx context.Context) (retErr error) {
//		ctx, span := scoped.StartSpan(ctx, "doWork", scoped.WithTimeout(30*time.Second))
//		defer scoped.EndSpan(span, &retErr)
//		...
//	}
package scoped

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const defaultTracerName = "k8s.io/kops"

// Span represents an active scoped operation backed by an OpenTelemetry span
// and an optional context cancellation function.
type Span struct {
	span   trace.Span
	cancel context.CancelFunc
}

type startConfig struct {
	tracerName string
	timeout    time.Duration
	spanOpts   []trace.SpanStartOption
}

// Option configures a span created by StartSpan.
type Option func(*startConfig)

// WithTimeout derives a child context with the given timeout and cancels it
// automatically when EndSpan is called. Non-positive durations are ignored.
func WithTimeout(d time.Duration) Option {
	return func(c *startConfig) {
		c.timeout = d
	}
}

// WithTracer overrides the default OpenTelemetry instrumentation scope name.
func WithTracer(name string) Option {
	return func(c *startConfig) {
		c.tracerName = name
	}
}

// WithAttributes attaches initial attributes to the span.
func WithAttributes(attrs ...attribute.KeyValue) Option {
	return func(c *startConfig) {
		if len(attrs) > 0 {
			c.spanOpts = append(c.spanOpts, trace.WithAttributes(attrs...))
		}
	}
}

// WithSpanKind sets the OpenTelemetry SpanKind for the span.
func WithSpanKind(kind trace.SpanKind) Option {
	return func(c *startConfig) {
		c.spanOpts = append(c.spanOpts, trace.WithSpanKind(kind))
	}
}

// StartSpan starts a new OpenTelemetry span as a child of any span in ctx.
// Callers should pair every StartSpan call with defer scoped.EndSpan(span, &err).
func StartSpan(ctx context.Context, name string, opts ...Option) (context.Context, *Span) {
	cfg := startConfig{
		tracerName: defaultTracerName,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	var cancel context.CancelFunc
	if cfg.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, cfg.timeout)
	}

	tracerName := cfg.tracerName
	if tracerName == "" {
		tracerName = defaultTracerName
	}

	ctx, otelSpan := otel.Tracer(tracerName).Start(ctx, name, cfg.spanOpts...)
	return ctx, &Span{
		span:   otelSpan,
		cancel: cancel,
	}
}

// EndSpan ends the span, records *errPtr as an error if non-nil, and releases
// any timeout context created by WithTimeout. Both span and errPtr may be nil.
func EndSpan(span *Span, errPtr *error) {
	if span == nil {
		return
	}
	if span.span != nil {
		if errPtr != nil && *errPtr != nil {
			span.span.RecordError(*errPtr)
			span.span.SetStatus(codes.Error, (*errPtr).Error())
		}
		span.span.End()
	}
	if span.cancel != nil {
		span.cancel()
	}
}

// SetAttributes adds attributes to the underlying OpenTelemetry span.
func (s *Span) SetAttributes(attrs ...attribute.KeyValue) {
	if s == nil || s.span == nil || len(attrs) == 0 {
		return
	}
	s.span.SetAttributes(attrs...)
}

// RecordError records an error event on the underlying OpenTelemetry span.
func (s *Span) RecordError(err error) {
	if s == nil || s.span == nil || err == nil {
		return
	}
	s.span.RecordError(err)
}
