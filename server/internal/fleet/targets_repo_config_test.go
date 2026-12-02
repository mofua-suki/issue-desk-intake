package fleet

import "testing"

func TestRepositoryDeployTargets(t *testing.T) {
	service := Service{FleetPath: "../../../fleet.json", AssignmentsPath: "../../../assignments.json"}
	targets, _, err := service.Targets()
	if err != nil {
		t.Fatalf("実設定から配備対象を取得: %v", err)
	}
	const ips = "mofua-suki/demo-image-rating"
	t.Run("x1-pro1", func(t *testing.T) {
		if got := targets[ips]; got != "x1-pro1" {
			t.Errorf("IPS の配備先 = %q、期待値 x1-pro1", got)
		}
	})
	t.Run("other_hosts", func(t *testing.T) {
		if host, ok := targets[ips]; !ok || host != "x1-pro1" {
			t.Errorf("IPS が x1-pro1 以外に割り当てられたか対象外: host=%q, present=%t", host, ok)
		}
		if host, ok := targets["mofua-suki/demo-image-generator"]; ok {
			t.Errorf("demo-image-generator が配備対象: %q", host)
		}
	})
}
