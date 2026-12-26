package worker

import (
	"sync"
	"time"

	"github.com/zubayermd-dev/ivy/internal/config"
	"github.com/zubayermd-dev/ivy/internal/model"
	"github.com/zubayermd-dev/ivy/pkg/logger"
	"go.bug.st/serial"
	"gorm.io/gorm"
)

type Manager struct {
	workers                 map[string]*ModemWorker
	activeICCIDs            map[string]string // iccid -> portName
	probedPorts             map[string]bool   // portName -> probed once while present
	draining                map[string]<-chan struct{} // portName -> done channel of a stopping worker
	callStateListeners      map[int]CallStateListener
	nextCallStateListenerID int
	mu                      sync.RWMutex
	stop                    chan struct{}
	wg                      sync.WaitGroup // tracks worker goroutines
	db                      *gorm.DB
}

func NewManager(db *gorm.DB) *Manager {
	return &Manager{
		workers:            make(map[string]*ModemWorker),
		activeICCIDs:       make(map[string]string),
		probedPorts:        make(map[string]bool),
		draining:           make(map[string]<-chan struct{}),
		callStateListeners: make(map[int]CallStateListener),
		stop:               make(chan struct{}),
		db:                 db,
	}
}

func (m *Manager) Start() {
	scanInterval := 3 * time.Second
	// Use config interval if set, but ensure it's reasonable
	if d, err := time.ParseDuration(config.AppConfig.Serial.ScanInterval); err == nil && d > 0 {
		scanInterval = d
	}

	logger.Log.Info("Worker Manager started, scanning ports every ", scanInterval)

	// Initial scan
	m.ScanAndManage()

	// Scheduled SMS processor
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.processScheduledSMS()
			case <-m.stop:
				return
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(scanInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.ScanAndManage()
			case <-m.stop:
				return
			}
		}
	}()
}

func (m *Manager) Stop() {
	close(m.stop)
	m.mu.Lock()
	for _, w := range m.workers {
		w.Stop()
	}
	m.mu.Unlock()
	// Wait for all worker goroutines to finish
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		logger.Log.Warn("Timeout waiting for workers to stop")
	}
}

func (m *Manager) ScanAndManage() {
	ports, err := serial.GetPortsList()
	if err != nil {
		logger.Log.Errorf("Failed to list serial ports: %v", err)
		return
	}

	// Filter excluded ports
	validPorts := make(map[string]bool)
	for _, p := range ports {
		if !isExcluded(p) {
			validPorts[p] = true
		}
	}

	m.mu.Lock()

	// Clean up draining entries whose goroutines have fully exited.
	for p, done := range m.draining {
		select {
		case <-done:
			delete(m.draining, p)
		default:
		}
	}

	// 1. Remove workers and probed marks for missing ports.
	for p, w := range m.workers {
		if !validPorts[p] {
			logger.Log.Infof("Port %s gone. Stopping worker...", p)
			w.Stop()
			m.unregisterWorkerLocked(p, w)
			delete(m.probedPorts, p)
		}
	}
	for p := range m.probedPorts {
		if !validPorts[p] {
			delete(m.probedPorts, p)
			logger.Log.Infof("Port %s removed from probed cache", p)
		}
	}

	// 2. Cleanup stopped workers. A port that hosted a real modem is allowed to
	// be re-probed once its worker goroutine has fully exited, so a transient
	// failure can recover without permanently losing the modem.
	for p, w := range m.workers {
		if !w.IsStopped() {
			continue
		}
		logger.Log.Warnf("Worker on %s stopped. Removing active worker entry.", p)
		knownModem := w.getModem() != nil && w.getModem().ICCID != ""
		m.unregisterWorkerLocked(p, w)
		if knownModem {
			delete(m.probedPorts, p)
		}
		// Track draining so we never start a second worker on the same port
		// while the old goroutine is still releasing the serial port.
		m.draining[p] = w.Done()
	}

	// 3. Probe only unprobed ports whose previous worker has fully exited.
	// Collect ports to start under the lock, then spawn goroutines after
	// releasing it, so workers that call back into the manager (e.g.
	// registerWorker) cannot block on this scan.
	type startEntry struct {
		port string
		w    *ModemWorker
	}
	var toStart []startEntry
	for p := range validPorts {
		if m.probedPorts[p] {
			continue
		}
		if done, ok := m.draining[p]; ok {
			select {
			case <-done:
				delete(m.draining, p)
			default:
				// Still draining; retry on the next scan.
				continue
			}
		}
		if _, exists := m.workers[p]; exists {
			continue
		}

		logger.Log.Infof("Found unprobed port: %s. Starting worker...", p)
		w := NewModemWorker(p, m.db, m)
		m.workers[p] = w
		m.probedPorts[p] = true
		toStart = append(toStart, startEntry{port: p, w: w})
	}

	m.mu.Unlock()

	for _, e := range toStart {
		m.wg.Add(1)
		go func(worker *ModemWorker) {
			defer m.wg.Done()
			worker.Start()
		}(e.w)
	}
}

func (m *Manager) unregisterWorkerLocked(port string, w *ModemWorker) {
	delete(m.workers, port)
	if w == nil {
		return
	}

	if w.getModem() != nil && w.getModem().ICCID != "" {
		delete(m.activeICCIDs, w.getModem().ICCID)
	}
}

func (m *Manager) IsRegisteredWorker(port, iccid string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	registeredPort, ok := m.activeICCIDs[iccid]
	return ok && registeredPort == port
}

// NotifyNewSMS triggers the primary worker to read a new SMS by index
func (m *Manager) NotifyNewSMS(index int) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Find the primary (registered) worker and trigger it to read the SMS
	for iccid, port := range m.activeICCIDs {
		if w, ok := m.workers[port]; ok && w != nil {
			logger.Log.Infof("[Manager] Triggering worker on %s to read SMS at index %d (ICCID: %s)", port, index, iccid)
			go w.readAndProcessSMS(index)
			return
		}
	}
}

func (m *Manager) RemoveWorkerByICCID(iccid string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	for port, w := range m.workers {
		if w == nil || w.modem == nil || w.modem.ICCID != iccid {
			continue
		}
		w.Stop()
		m.unregisterWorkerLocked(port, w)
		return true
	}

	delete(m.activeICCIDs, iccid)
	return false
}

func (m *Manager) processScheduledSMS() {
	var list []model.ScheduledSMS
	if err := m.db.Where("status = ? AND send_at <= ?", "pending", time.Now()).Find(&list).Error; err != nil {
		return
	}
	for _, s := range list {
		w := m.GetWorkerByICCID(s.ICCID)
		if w == nil {
			continue
		}
		if err := w.SendSMS(s.Phone, s.Message); err != nil {
			m.db.Model(&model.ScheduledSMS{}).Where("id = ?", s.ID).Update("status", "failed")
		} else {
			m.db.Model(&model.ScheduledSMS{}).Where("id = ?", s.ID).Update("status", "sent")
		}
	}
	}

	func (m *Manager) SelectBestModem() string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var bestICCID string
	bestSignal := -1
	for _, w := range m.workers {
		if w == nil || w.IsBusy() {
			continue
		}
		if m := w.getModem(); m != nil && m.ICCID != "" && m.SignalStrength > bestSignal {
			bestSignal = m.SignalStrength
			bestICCID = m.ICCID
		}
	}
	return bestICCID
}

func isExcluded(port string) bool {
	for _, excluded := range config.AppConfig.Serial.ExcludePorts {
		if port == excluded {
			return true
		}
	}

	return false
}

func (m *Manager) GetWorkerByICCID(iccid string) *ModemWorker {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Prefer the primary (registered) worker for this ICCID.
	if port, ok := m.activeICCIDs[iccid]; ok {
		if w, ok := m.workers[port]; ok && w != nil && !w.IsStopped() {
			return w
		}
	}

	// Fallback: any non-stopped worker claiming this ICCID.
	for _, w := range m.workers {
		if w.IsStopped() {
			continue
		}
		if w.modem != nil && w.modem.ICCID == iccid {
			return w
		}
	}
	return nil
}

func (m *Manager) RegisterICCID(port, iccid string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if existingPort, exists := m.activeICCIDs[iccid]; exists {
		if existingPort != port {
			return false // Already claimed by another port
		}
		// Same port, ok
		return true
	}

	m.activeICCIDs[iccid] = port
	return true
}

func (m *Manager) UnregisterICCID(iccid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.activeICCIDs, iccid)
}
