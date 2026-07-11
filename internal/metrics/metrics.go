package metrics

import (
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	publicIPMetric = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "homelab_public_ip_numeric",
			Help: "Numeric representation of the public IPv4 address",
		},
		[]string{"public_ip"},
	)

	publicIPLastUpdate = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "homelab_public_ip_last_success_unix",
		Help: "Unix timestamp of the last successful public IP metric update",
	})

	publicIPMetricState = struct {
		sync.Mutex
		publicIP string
	}{}
)

func init() {
	prometheus.MustRegister(publicIPMetric)
	prometheus.MustRegister(publicIPLastUpdate)

	if nixMetricsEnabled() {
		prometheus.MustRegister(NewNixOSCollector())
		log.Println("Registered NixOS metrics collector")
	} else {
		log.Println("NixOS metrics collector disabled")
	}

	go func() {
		updatePublicIPMetric()

		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()

		for range ticker.C {
			updatePublicIPMetric()
		}
	}()
}

func nixMetricsEnabled() bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv("ENABLE_NIXOS_METRICS")))

	switch value {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func Handler() http.Handler {
	r := chi.NewRouter()
	r.Handle("/metrics", promhttp.Handler())
	return r
}

func updatePublicIPMetric() {
	publicIP, err := getPublicIP()
	if err != nil {
		log.Printf("Unable to update public IP metric: %v", err)
		return
	}

	publicIPNum, err := convertIPv4ToUint32(publicIP)
	if err != nil {
		log.Printf(
			"Unable to convert public IP %q to numeric form: %v",
			publicIP,
			err,
		)
		return
	}

	publicIPMetricState.Lock()
	defer publicIPMetricState.Unlock()

	// Changing a label creates a new Prometheus time series. Delete the
	// previous series so the exporter does not continue exposing the old IP.
	if publicIPMetricState.publicIP != "" &&
		publicIPMetricState.publicIP != publicIP {
		publicIPMetric.DeleteLabelValues(publicIPMetricState.publicIP)
	}

	publicIPMetric.
		WithLabelValues(publicIP).
		Set(float64(publicIPNum))

	publicIPLastUpdate.Set(float64(time.Now().Unix()))
	publicIPMetricState.publicIP = publicIP

	log.Printf(
		"Updated public IP metric: public_ip=%s numeric=%d",
		publicIP,
		publicIPNum,
	)
}

func getPublicIP() (string, error) {
	log.Println("Getting public IP")

	req, err := http.NewRequest(
		http.MethodGet,
		"https://icanhazip.com",
		nil,
	)
	if err != nil {
		return "", err
	}

	req.Header.Set("User-Agent", "homelab-metrics")

	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("Error getting public IP from %s: %v", req.URL, err)
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK ||
		resp.StatusCode >= http.StatusMultipleChoices {
		return "", errors.New(
			"public IP service returned status " + resp.Status,
		)
	}

	ipBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	publicIP := strings.TrimSpace(string(ipBytes))
	parsedIP := net.ParseIP(publicIP)

	if parsedIP == nil {
		return "", errors.New("invalid IP returned from service")
	}

	if parsedIP.To4() == nil {
		return "", errors.New("IPv6 public address is not supported")
	}

	log.Printf("Successfully retrieved public IP: %s", publicIP)

	return publicIP, nil
}

func convertIPv4ToUint32(ipStr string) (uint32, error) {
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return 0, &net.AddrError{
			Err:  "invalid IPv4 address",
			Addr: ipStr,
		}
	}

	return binary.BigEndian.Uint32(ip), nil
}
