package energy

import (
	"fmt"
	"strconv"
)

// MeasuredIdle is the power, in watts, the machine draws when nothing runs.
//
// Kepler calls active only the machine's power times its CPU usage ratio: with
// one busy CPU out of 20, a VM gets about 1/20 of the power even though the
// load caused most of it. With the idle power measured, everything above it is
// caused by the load, and is shared the way Kepler shares active power: by CPU
// time.
type MeasuredIdle float64

const (
	nodePower   = `sum(rate(kepler_node_cpu_joules_total{zone="package"}[2m]))`
	activePower = `sum(rate(kepler_node_cpu_active_joules_total{zone="package"}[2m]))`
)

func (w MeasuredIdle) String() string { return strconv.FormatFloat(float64(w), 'f', -1, 64) }

// MachinePower is the whole power of the machine.
func (w MeasuredIdle) MachinePower() string { return nodePower }

// IdlePower is the idle power, never above what the machine draws.
func (w MeasuredIdle) IdlePower() string { return fmt.Sprintf(`clamp_max(%s, %s)`, nodePower, w) }

// VMPower is the power the VMs cause: their share of Kepler's active power,
// applied to all the power above idle.
func (w MeasuredIdle) VMPower(vms []string) string {
	return fmt.Sprintf(`sum(rate(kepler_vm_cpu_joules_total{vm_name=~"%s",zone="package",state="running"}[2m]))`+
		` * scalar(clamp_min(%s - %s, 0) / %s)`, anyOf(vms), nodePower, w, activePower)
}
