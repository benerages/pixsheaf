package sandbox

import "testing"

// Apply is irreversible, so it is tested through a job process in package
// jobexec. Here, Probe must report no restrictions for the test process.
func TestProbeWithoutSandbox(t *testing.T) {
	r := Probe()
	if r.SocketDenied || r.ExecDenied || r.PidfdDenied || r.FileCreateDenied || r.OutsideReadDenied {
		t.Errorf("Probe reports restrictions in an unrestricted process: %+v", r)
	}
	if r.OpenFilesLimit == 0 {
		t.Errorf("Probe did not read RLIMIT_NOFILE: %+v", r)
	}
}

func TestSignalsScoped(t *testing.T) {
	for abi, want := range map[int]bool{0: false, 1: false, 5: false, 6: true, 7: true} {
		if got := (Report{LandlockABI: abi}).SignalsScoped(); got != want {
			t.Errorf("ABI %d: SignalsScoped() = %v, want %v", abi, got, want)
		}
	}
}
