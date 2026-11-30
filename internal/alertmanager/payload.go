// Package alertmanager holds the Alertmanager webhook payload (version 4).
// See https://prometheus.io/docs/alerting/latest/configuration/#webhook_config.
package alertmanager

import "time"

// Status values used by Alertmanager for groups and alerts.
const (
	StatusFiring   = "firing"
	StatusResolved = "resolved"
)

// Message is the JSON body Alertmanager POSTs to a webhook receiver.
type Message struct {
	Version           string            `json:"version"`
	GroupKey          string            `json:"groupKey"`
	TruncatedAlerts   int               `json:"truncatedAlerts"`
	Status            string            `json:"status"`
	Receiver          string            `json:"receiver"`
	GroupLabels       map[string]string `json:"groupLabels"`
	CommonLabels      map[string]string `json:"commonLabels"`
	CommonAnnotations map[string]string `json:"commonAnnotations"`
	ExternalURL       string            `json:"externalURL"`
	Alerts            []Alert           `json:"alerts"`
}

// Alert is one alert inside a Message.
type Alert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
}

// Resolved reports whether the alert has stopped firing.
func (a Alert) Resolved() bool { return a.Status == StatusResolved }
