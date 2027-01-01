import Foundation
import ACP
import ACPModel

/// 把 ACP 反向请求接到 UI 上。
/// TreeAgent 只会发 session/request_permission；文件系统和终端委托它自己实现，不会回调我们。
final class AgentUIDelegate: ClientDelegate, @unchecked Sendable {
    weak var model: AgentModel?

    // MARK: 权限

    func handlePermissionRequest(request: RequestPermissionRequest) async throws -> RequestPermissionResponse {
        let choice: PermissionChoice
        if let model {
            choice = await model.askPermission(request)
        } else {
            choice = .cancel
        }
        return PermissionOutcomeBuilder.response(for: choice, options: request.options)
    }

    // MARK: 文件系统（未声明能力，正常不会被调用）

    func handleFileReadRequest(
        _ path: String,
        sessionId: String,
        line: Int?,
        limit: Int?
    ) async throws -> ReadTextFileResponse {
        throw ClientError.invalidResponse
    }

    func handleFileWriteRequest(
        _ path: String,
        content: String,
        sessionId: String
    ) async throws -> WriteTextFileResponse {
        throw ClientError.invalidResponse
    }

    // MARK: 终端（未声明能力，正常不会被调用）

    func handleTerminalCreate(
        command: String,
        sessionId: String,
        args: [String]?,
        cwd: String?,
        env: [EnvVariable]?,
        outputByteLimit: Int?
    ) async throws -> CreateTerminalResponse {
        throw ClientError.invalidResponse
    }

    func handleTerminalOutput(
        terminalId: TerminalId,
        sessionId: String
    ) async throws -> TerminalOutputResponse {
        throw ClientError.invalidResponse
    }

    func handleTerminalWaitForExit(
        terminalId: TerminalId,
        sessionId: String
    ) async throws -> WaitForExitResponse {
        throw ClientError.invalidResponse
    }

    func handleTerminalKill(
        terminalId: TerminalId,
        sessionId: String
    ) async throws -> KillTerminalResponse {
        throw ClientError.invalidResponse
    }

    func handleTerminalRelease(
        terminalId: TerminalId,
        sessionId: String
    ) async throws -> ReleaseTerminalResponse {
        throw ClientError.invalidResponse
    }
}
