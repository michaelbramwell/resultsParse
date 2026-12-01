// ResultsNotifier: posts a notification; clicking it reveals the given paths in Finder.
// Usage: ResultsNotifier -title T -message M [-open PATH]...
//        ResultsNotifier -authorize   (one-time permission prompt; waits for the user)
// Launched by macOS with no args when a notification is clicked after this process has exited.
import AppKit
import UserNotifications

struct Request {
    var title = "", message = "", open: [String] = []
}

func parse(_ args: [String]) -> Request? {
    var r = Request()
    var it = args.makeIterator()
    while let a = it.next() {
        switch a {
        case "-title": r.title = it.next() ?? ""
        case "-message": r.message = it.next() ?? ""
        case "-open": if let p = it.next() { r.open.append(p) }
        default: break
        }
    }
    return r.title.isEmpty && r.message.isEmpty ? nil : r
}

func fail(_ msg: String) -> Never {
    FileHandle.standardError.write(Data("ResultsNotifier: \(msg)\n".utf8))
    exit(1)
}

// opens each path's parent in Finder with the item highlighted
func reveal(_ paths: [String]) {
    let urls = paths.filter { FileManager.default.fileExists(atPath: $0) }.map { URL(fileURLWithPath: $0) }
    if !urls.isEmpty {
        NSWorkspace.shared.activateFileViewerSelecting(urls)
    }
}

final class Delegate: NSObject, NSApplicationDelegate, UNUserNotificationCenterDelegate {
    let center = UNUserNotificationCenter.current()

    // must be set before launch finishes or the click response is dropped
    func applicationWillFinishLaunching(_ n: Notification) { center.delegate = self }

    func applicationDidFinishLaunching(_ n: Notification) {
        let args = Array(CommandLine.arguments.dropFirst())
        if args == ["-authorize"] { return authorize() }
        let r = parse(args)
        // never linger; a post still pending here usually means an unanswered permission prompt
        DispatchQueue.main.asyncAfter(deadline: .now() + 20) {
            if r != nil { fail("timed out; allow Results Converter in System Settings → Notifications") }
            NSApp.terminate(nil)
        }
        guard let r else { return }

        let content = UNMutableNotificationContent()
        content.title = r.title
        content.body = r.message
        content.sound = .default
        content.threadIdentifier = "resultsparse"
        content.userInfo = ["open": r.open]
        let req = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)

        center.requestAuthorization(options: [.alert, .sound]) { granted, err in
            guard granted else { fail("not authorized: \(err?.localizedDescription ?? "allow Results Converter in System Settings → Notifications")") }
            self.center.add(req) { err in
                if let err { fail(err.localizedDescription) }
                DispatchQueue.main.async { NSApp.terminate(nil) }
            }
        }
    }

    // a prompt cut short by the 20 s watchdog gets recorded as "not allowed", so this waits much longer
    func authorize() {
        DispatchQueue.main.asyncAfter(deadline: .now() + 300) { fail("no answer to the permission prompt") }
        center.requestAuthorization(options: [.alert, .sound]) { granted, err in
            guard granted else { fail("not authorized: \(err?.localizedDescription ?? "denied"); enable Results Converter in System Settings → Notifications") }
            print("notifications allowed")
            DispatchQueue.main.async { NSApp.terminate(nil) }
        }
    }

    func userNotificationCenter(_ c: UNUserNotificationCenter, didReceive resp: UNNotificationResponse,
                                withCompletionHandler done: @escaping () -> Void) {
        reveal(resp.notification.request.content.userInfo["open"] as? [String] ?? [])
        done()
        NSApp.terminate(nil)
    }

    func userNotificationCenter(_ c: UNUserNotificationCenter, willPresent n: UNNotification,
                                withCompletionHandler done: @escaping (UNNotificationPresentationOptions) -> Void) {
        done([.banner, .sound])
    }
}

let app = NSApplication.shared
let delegate = Delegate()
app.delegate = delegate
app.run()
