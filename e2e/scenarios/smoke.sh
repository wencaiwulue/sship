SCENARIOS=("pass" "fail" "infra" "timeout" "after_failure")
scenario_pass() { printf 'pass ran\n'; }
scenario_fail() { printf 'password=runner-test-secret\n'; return 1; }
scenario_infra() { return 90; }
scenario_timeout() { sleep 2; }
scenario_after_failure() { printf 'after_failure ran\n'; }
cleanup_smoke() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
