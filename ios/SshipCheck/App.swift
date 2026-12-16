import SwiftUI
import Mobile

// SshipCheck runs the engine self-check once when it starts, writes the
// result to Documents/selfcheck.json, prints it and exits.
@main
struct SshipCheckApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        WindowGroup {
            ResultView()
        }
    }
}

// ResultView shows the result text once the self-check has written it.
struct ResultView: View {
    @ObservedObject var model = SelfCheckModel.shared

    var body: some View {
        ScrollView {
            Text(model.text)
                .font(.system(size: 12, design: .monospaced))
                .padding()
        }
    }
}

// SelfCheckModel holds the text of the result for the only page of the app.
final class SelfCheckModel: ObservableObject {
    static let shared = SelfCheckModel()
    @Published var text = "sship self-check is running"
}

final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        DispatchQueue.global(qos: .userInitiated).async { self.runSelfCheck() }
        return true
    }

    private func runSelfCheck() {
        let environment = ProcessInfo.processInfo.environment
        var input = MobileSelfCheckInput()
        input.addr = environment["SSHIP_SSH_ADDR"] ?? ""
        input.user = environment["SSHIP_SSH_USER"] ?? ""
        input.password = environment["SSHIP_SSH_PASSWORD"] ?? ""
        input.port = Int32(environment["SSHIP_SERVER_PORT"] ?? "") ?? 0
        input.echoAddress = environment["SSHIP_ECHO_ADDR"] ?? ""
        input.packets = Int32(environment["SSHIP_PACKETS"] ?? "") ?? 2000
        input.payload = Int32(environment["SSHIP_PAYLOAD"] ?? "") ?? 1200

        guard let footprintBefore = processFootprintBytes() else {
            print("sship self-check: cannot read the process memory")
            exit(1)
        }
        guard let result = MobileRunSelfCheck(input) else {
            print("sship self-check: the self-check returned no result")
            exit(1)
        }
        guard let footprintAfter = processFootprintBytes() else {
            print("sship self-check: cannot read the process memory")
            exit(1)
        }
        let report = Report(
            step: result.step,
            error: result.error,
            sent: result.sent,
            received: result.received,
            bytes: result.bytes,
            elapsedMs: result.elapsedMs,
            throughputMbps: result.throughput,
            goSysBytes: result.goSysBytes,
            goHeapBytes: result.goHeapBytes,
            goroutines: result.goroutines,
            processFootprintBeforeBytes: footprintBefore,
            processFootprintBytes: footprintAfter
        )

        do {
            let data = try JSONEncoder().encode(report)
            let documents = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            try data.write(to: documents.appendingPathComponent("selfcheck.json"), options: .atomic)
            let text = String(data: data, encoding: .utf8) ?? ""
            DispatchQueue.main.async { SelfCheckModel.shared.text = text }
            print(text)
        } catch {
            print("sship self-check: cannot write the result: \(error)")
            exit(1)
        }
        Thread.sleep(forTimeInterval: 5)
        exit(0)
    }

    // processFootprintBytes returns the physical memory the system charges to
    // this process, or nil when the system does not report it.
    private func processFootprintBytes() -> UInt64? {
        var info = task_vm_info_data_t()
        var count = mach_msg_type_number_t(
            MemoryLayout<task_vm_info_data_t>.size / MemoryLayout<natural_t>.size)
        let status = withUnsafeMutablePointer(to: &info) { pointer in
            pointer.withMemoryRebound(to: integer_t.self, capacity: Int(count)) { rebound in
                task_info(mach_task_self_, task_flavor_t(TASK_VM_INFO), rebound, &count)
            }
        }
        return status == KERN_SUCCESS ? info.phys_footprint : nil
    }
}

// Report is the content of selfcheck.json.
struct Report: Codable {
    var step: String
    var error: String
    var sent: Int64
    var received: Int64
    var bytes: Int64
    var elapsedMs: Int64
    var throughputMbps: Double
    var goSysBytes: Int64
    var goHeapBytes: Int64
    var goroutines: Int32
    var processFootprintBeforeBytes: UInt64
    var processFootprintBytes: UInt64
}
