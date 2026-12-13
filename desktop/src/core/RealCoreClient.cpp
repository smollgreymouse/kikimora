#include "RealCoreClient.h"

#include "Logging.h"

#include <QHash>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QSysInfo>
#include <QTimer>
#include <QUuid>

#include <iterator>
#include <utility>

namespace {

// The core publishes a revision about four times a second: handshake ages and observer
// ticks change the snapshot even when nothing visible moved. Rebuilding the role model on
// every revision saturates the UI thread, which is what made the connect button feel
// frozen. This signature covers only what the UI renders.
QString snapshotSignature(const QVector<RoleSnapshot> &roles)
{
	QStringList parts;
	parts.reserve(roles.size());
	for (const RoleSnapshot &role : roles) {
		parts << role.id + QLatin1Char('|') + role.label + QLatin1Char('|') +
                 role.protocol + QLatin1Char('|') + role.server + QLatin1Char('|') +
                 role.state + QLatin1Char('|') + role.stateText + QLatin1Char('|') +
                 role.interfaceName + QLatin1Char('|') + role.lastError + QLatin1Char('|') +
                 role.availableActions.join(QLatin1Char(',')) + QLatin1Char('|') +
                 QString::number(role.pid) + QLatin1Char('|') +
                 QString::number(role.generation) + QLatin1Char('|') +
                 role.resolvedEndpoints.join(QLatin1Char(',')) + QLatin1Char('|') +
                 role.endpointLastError + QLatin1Char('|') +
                 QString::number(role.appliedUnderlayEpoch) + QLatin1Char('|') +
                 role.parkedPrefixes.join(QLatin1Char(',')) + QLatin1Char('|') +
                 QString::number(role.leshyIpv6) + QLatin1Char('|') +
                 QString::number(role.ipv4Configured) + QString::number(role.ipv4Ready) +
                 QLatin1Char('|') + role.ipv4Reason + QLatin1Char('|') +
                 QString::number(role.ipv6Configured) + QString::number(role.ipv6Ready) +
                 QLatin1Char('|') + role.ipv6Reason + QLatin1Char('|') +
                 QString::fromUtf8(QJsonDocument(QJsonObject::fromVariantMap(role.selectedRoutes))
                                       .toJson(QJsonDocument::Compact));
	}
	return parts.join(QLatin1Char('\n'));
}

} // namespace

namespace {
constexpr int apiVersion = 3;

QString displayState(QString value)
{
    if (value.compare(QStringLiteral("online"), Qt::CaseInsensitive) == 0 ||
        value.compare(QStringLiteral("ready"), Qt::CaseInsensitive) == 0)
        return QStringLiteral("Ready");
    if (value.compare(QStringLiteral("connecting"), Qt::CaseInsensitive) == 0 ||
        value.compare(QStringLiteral("starting"), Qt::CaseInsensitive) == 0)
        return QStringLiteral("Connecting");
    if (value.compare(QStringLiteral("degraded"), Qt::CaseInsensitive) == 0 ||
        value.compare(QStringLiteral("recovering"), Qt::CaseInsensitive) == 0)
        return QStringLiteral("Recovering");
    if (value.compare(QStringLiteral("failed"), Qt::CaseInsensitive) == 0)
        return QStringLiteral("Failed");
    if (value.compare(QStringLiteral("stopped"), Qt::CaseInsensitive) == 0)
        return QStringLiteral("Stopped");
    return value.isEmpty() ? QStringLiteral("Connecting") : value;
}
}

// 09G-W1.4: the exact wire values for the typed transport problem state.
static QString connectionProblemText(CoreSocket::CoreSocketProblem problem)
{
    switch (problem) {
    case CoreSocket::CoreSocketProblem::AccessDenied:
        return QStringLiteral("access-denied");
    case CoreSocket::CoreSocketProblem::ServerMissing:
        return QStringLiteral("server-missing");
    case CoreSocket::CoreSocketProblem::ConnectionRefused:
        return QStringLiteral("connection-refused");
    case CoreSocket::CoreSocketProblem::Other:
        return QStringLiteral("other");
    case CoreSocket::CoreSocketProblem::None:
        break;
    }
    return QStringLiteral("none");
}

RealCoreClient::RealCoreClient(QObject *parent)
    : RealCoreClient(defaultSocketPath(), parent)
{
}

RealCoreClient::RealCoreClient(const QString &socketPath, QObject *parent)
    : CoreBackend(parent)
    , socket(new CoreSocket(this))
    , m_socketPath(socketPath)
    , m_platformName(QSysInfo::productType())
{
    connect(socket, &CoreSocket::connected, this, &RealCoreClient::sendHandshake);
    connect(socket, &CoreSocket::readyRead, this, &RealCoreClient::processIncomingMessage);
    connect(socket, &CoreSocket::disconnected, this, &RealCoreClient::setDisconnected);
    connect(socket, &CoreSocket::errorOccurred, this, [this]() {
        m_coreState = QStringLiteral("Unavailable");
        // Surface why the core is unreachable: a bare "Unavailable" hides
        // the one thing the operator can fix. The typed problem (09G-W1.4)
        // keeps an access denial distinct from a missing server; neither
        // is an API incompatibility.
        m_connectionProblem = connectionProblemText(socket->lastProblem());
        const QString reason = socket->lastError();
        if (!reason.isEmpty()) {
            m_lastCommandError = QStringLiteral("core socket: %1").arg(reason);
        }
        emit snapshotChanged();
        // A refused initial dial emits errorOccurred only (no disconnected
        // signal): the UI must retry here too, or "UI started before the
        // core" - and the autostart race that produces it - leaves the UI
        // permanently Unavailable.
        scheduleReconnect();
    });
    connectToCore();
}

RealCoreClient::~RealCoreClient()
{
    // Teardown can happen while QQmlApplicationEngine is already releasing
    // its bindings. Do not let abort() synchronously deliver socket callbacks
    // into the half-destroyed UI/client graph.
    socket->blockSignals(true);
    socket->abort();
}

QString RealCoreClient::defaultSocketPath()
{
#ifdef Q_OS_WIN
    // The Windows service publishes its control socket on the same AF_UNIX path.
    return QStringLiteral("C:/ProgramData/Kikimora/core.sock");
#else
    return QStringLiteral("/run/kikimora/core.sock");
#endif
}

bool RealCoreClient::isSocketAvailable(const QString &socketPath, int timeoutMs)
{
    CoreSocket probe;
    probe.connectToServer(socketPath);
    const bool connected = probe.waitForConnected(timeoutMs);
    probe.abort();
    return connected;
}

QString RealCoreClient::backendKind() const { return QStringLiteral("real"); }
QString RealCoreClient::platformName() const { return m_platformName; }
QString RealCoreClient::coreState() const { return m_coreState; }
QString RealCoreClient::connectionProblem() const { return m_connectionProblem; }
QString RealCoreClient::activeProfile() const { return m_activeProfile; }
QStringList RealCoreClient::profiles() const { return m_profiles; }
QString RealCoreClient::underlaySummary() const { return m_underlaySummary; }
QVariantMap RealCoreClient::underlay() const { return m_underlay; }
QString RealCoreClient::lastCommandError() const { return m_lastCommandError; }
QString RealCoreClient::lastCommandMessage() const { return m_commandMessage; }
QString RealCoreClient::aggregateState() const { return m_aggregateState; }

QString RealCoreClient::aggregateStateText() const
{
    // Managed authority is the operator-safety truth: a managed core that
    // lost its route authority must never present as Protected, whatever the
    // tunnel aggregate says (P0-UI1).
    if (m_managedMode && !m_routeAuthorityReady)
        return QStringLiteral("Routing authority lost");
    if (m_aggregateState == QStringLiteral("Ready")) return QStringLiteral("Protected");
    if (m_aggregateState == QStringLiteral("Connecting")) return QStringLiteral("Connecting all tunnels…");
    if (m_aggregateState == QStringLiteral("WaitingForUnderlay")) return QStringLiteral("Waiting for physical network");
    if (m_aggregateState == QStringLiteral("Recovering")) return QStringLiteral("Partially protected · recovering");
    // The core reports PartiallyReady when some desired roles are already up
    // (toad/internal/core/snapshot.go). Falling through to "Not connected"
    // used to hide live tunnels behind a disconnected label.
    if (m_aggregateState == QStringLiteral("PartiallyReady")) return QStringLiteral("Partially protected");
    if (m_aggregateState == QStringLiteral("Failed") || m_aggregateState == QStringLiteral("Degraded"))
        return QStringLiteral("Protection degraded");
    return QStringLiteral("Not connected");
}

QString RealCoreClient::aggregateActionText() const
{
    // The label must state what the button will actually do. Every aggregate
    // except the settled terminal ones still wants tunnels, so disconnect-all
    // is the honest action there. "Recovering" and "PartiallyReady" previously
    // fell through to CONNECT, which the core treats as a no-op because every
    // role is already enabled (control.go ConnectAll bumps the operation only
    // for roles that were disabled) — the button looked dead.
    if (m_aggregateState.isEmpty() ||
        m_aggregateState == QStringLiteral("Stopped") ||
        m_aggregateState == QStringLiteral("Failed"))
        return QStringLiteral("CONNECT");
    return QStringLiteral("DISCONNECT");
}

qulonglong RealCoreClient::revision() const { return m_revision; }
bool RealCoreClient::leshySupported() const { return m_leshySupported; }
RoleListModel *RealCoreClient::roles() { return &m_roles; }

// The channel is actionable only when this connection completed a compatible
// handshake AND an authoritative snapshot arrived AND the core finished its
// own startup AND no mode transition is in flight.
bool RealCoreClient::commandChannelReady() const
{
    return m_apiCompatible && m_authoritativeSnapshot && m_startupReady &&
           m_modeTransition == QStringLiteral("none");
}

bool RealCoreClient::safeToMutate() const
{
    // 09G-W4.8: a profile switch owns the composition while it runs; the core
    // rejects every other policy mutation, so the UI must not offer one.
    if (m_compositionTransitionActive) return false;
    return commandChannelReady() && (!m_managedMode || m_routeAuthorityReady);
}

bool RealCoreClient::diagnosticsMutable() const
{
    return m_apiCompatible && m_startupReady && m_modeTransition == QStringLiteral("none");
}

RealCoreClient::CommandClass RealCoreClient::commandClass(const QString &method)
{
    static const QHash<QString, CommandClass> classes{
        {QStringLiteral("ConnectAll"), CommandClass::Mutate},
        {QStringLiteral("ConnectRole"), CommandClass::Mutate},
        {QStringLiteral("RetryRole"), CommandClass::Mutate},
        {QStringLiteral("ValidateRole"), CommandClass::Mutate},
        {QStringLiteral("RediscoverEndpoints"), CommandClass::Mutate},
        {QStringLiteral("SetActiveProfile"), CommandClass::Mutate},
        {QStringLiteral("CreateTunnel"), CommandClass::Mutate},
        {QStringLiteral("CreateProfile"), CommandClass::Mutate},
        {QStringLiteral("SetTunnelProfiles"), CommandClass::Mutate},
        {QStringLiteral("RemoveTunnel"), CommandClass::Mutate},
        {QStringLiteral("SetRoutingList"), CommandClass::Mutate},
        {QStringLiteral("SetBypassMode"), CommandClass::Mutate},
        {QStringLiteral("UpdateRole"), CommandClass::Mutate},
        // 09G-W4.8: the profile lifecycle and the per-profile default policy.
        // DisconnectDefaultRole is Mutate, not Disconnect: it changes the
        // default-route policy before the disconnect, so it needs the stricter
        // safeToMutate gate.
        {QStringLiteral("SetProfileDefault"), CommandClass::Mutate},
        {QStringLiteral("RenameProfile"), CommandClass::Mutate},
        {QStringLiteral("RemoveProfile"), CommandClass::Mutate},
        {QStringLiteral("DisconnectDefaultRole"), CommandClass::Mutate},
        {QStringLiteral("SetRoleIPv6"), CommandClass::Mutate},
        // 09G-W3.8: no product mutation may fall through to Channel.
        {QStringLiteral("ImportTunnel"), CommandClass::Mutate},
        {QStringLiteral("CreateOpenConnectTunnel"), CommandClass::Mutate},
        {QStringLiteral("DisconnectAll"), CommandClass::Disconnect},
        {QStringLiteral("DisconnectRole"), CommandClass::Disconnect},
        {QStringLiteral("GetDiagnosticsSnapshot"), CommandClass::DiagnosticsRead},
        {QStringLiteral("GetRoutingLists"), CommandClass::DiagnosticsRead},
        {QStringLiteral("SetDiagnosticsCapture"), CommandClass::DiagnosticsMutate},
    };
    return classes.value(method, CommandClass::Channel);
}

bool RealCoreClient::commandAllowed(CommandClass cls) const
{
    switch (cls) {
    case CommandClass::Mutate: return safeToMutate();
    case CommandClass::Disconnect: return safeToDisconnect();
    case CommandClass::DiagnosticsRead: return diagnosticsAvailable();
    case CommandClass::DiagnosticsMutate: return diagnosticsMutable();
    case CommandClass::Channel: break;
    }
    return true;
}

QString RealCoreClient::blockedReason(bool apiCompatible, bool authoritative,
                                      bool startupReady, const QString &modeTransition,
                                      bool managed, bool routeAuthorityReady)
{
    if (!apiCompatible)
        return QStringLiteral("the core API is not compatible");
    if (!authoritative || !startupReady)
        return QStringLiteral("the core has not finished starting");
    if (modeTransition != QStringLiteral("none"))
        return QStringLiteral("a mode transition is in progress");
    if (managed && !routeAuthorityReady)
        return QStringLiteral("routing authority is unavailable");
    return QStringLiteral("the core is unreachable");
}

void RealCoreClient::reportBlocked(const QString &method)
{
    const QString reason = blockedReason(m_apiCompatible, m_authoritativeSnapshot,
                                         m_startupReady, m_modeTransition,
                                         m_managedMode, m_routeAuthorityReady);
    m_lastCommandError = QStringLiteral("%1 blocked: %2").arg(method, reason);
    uiLog(QStringLiteral("blocked %1").arg(method));
    emit snapshotChanged();
}

// 09G-W2.3: the request-scoped mutation path. A blocked class completes its
// own request locally (queued, so QML owns the id first) and never sends a
// frame; an allowed class registers the pending completion and sends.
QString RealCoreClient::sendMutation(const QString &method, const QJsonObject &params)
{
    const CommandClass cls = commandClass(method);
    // sendMutation is only for the mutating classes; reads and channel traffic
    // must go through sendReadRequest/sendRequestFrame.
    Q_ASSERT(cls == CommandClass::Mutate || cls == CommandClass::Disconnect
             || cls == CommandClass::DiagnosticsMutate);
    const QString id = QUuid::createUuid().toString(QUuid::WithoutBraces);
    if (!commandAllowed(cls)) {
        return blockedMutation(
            method, blockedReason(m_apiCompatible, m_authoritativeSnapshot,
                                  m_startupReady, m_modeTransition, m_managedMode,
                                  m_routeAuthorityReady));
    }
    // A new user command supersedes the previous command-scoped error; the
    // reply below sets a fresh one when it fails.
    m_lastCommandError.clear();
    m_pendingCommands.insert(id, PendingCommand{method});
    sendRequestFrame(method, params, id);
    return id;
}

QString RealCoreClient::blockedMutation(const QString &method, const QString &reason)
{
    const QString id = QUuid::createUuid().toString(QUuid::WithoutBraces);
    m_lastCommandError = QStringLiteral("%1 blocked: %2").arg(method, reason);
    uiLog(QStringLiteral("blocked %1").arg(method));
    emit snapshotChanged();
    emitCommandFinishedQueued(id, method, false, m_lastCommandError);
    return id;
}

void RealCoreClient::sendReadRequest(const QString &method, const QJsonObject &params,
                                     const QString &id)
{
    // The read gate applies, but a blocked read never registers a pending
    // completion and never emits commandFinished.
    if (!commandAllowed(commandClass(method))) {
        reportBlocked(method);
        return;
    }
    // A successful interaction clears the stale command-scoped error; the
    // reply below sets a fresh one when it fails. Streamed snapshots never
    // touch this field, so an unrelated push cannot resurrect or clear it.
    m_lastCommandError.clear();
    sendRequestFrame(method, params, id);
}

void RealCoreClient::sendRequestFrame(const QString &method, const QJsonObject &params,
                                      const QString &id)
{
    QJsonObject request{{QStringLiteral("version"), apiVersion},
                        {QStringLiteral("id"), id},
                        {QStringLiteral("method"), method}};
    for (auto it = params.begin(); it != params.end(); ++it) request.insert(it.key(), it.value());
    sendMessage(request);
}

QString RealCoreClient::toggleAll()
{
    return aggregateActionText() == QStringLiteral("DISCONNECT") ? disconnectAll() : connectAll();
}

QString RealCoreClient::connectAll() { return sendMutation(QStringLiteral("ConnectAll")); }
QString RealCoreClient::disconnectAll() { return sendMutation(QStringLiteral("DisconnectAll")); }

// 09G-W2.2: role mutations address the role by its stable id. The id is
// resolved to the current snapshot ONLY to validate the requested action
// against the core-reported available_actions; the request body always
// carries the provided stable id.
QString RealCoreClient::roleAction(const QString &roleId)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId) return {};
    if (!role.availableActions.isEmpty())
        return roleActionByName(roleId, role.availableActions.first());
    return roleActionByName(roleId, role.state == QStringLiteral("Stopped")
                                        ? QStringLiteral("connect")
                                        : QStringLiteral("disconnect"));
}

QString RealCoreClient::roleActionByName(const QString &roleId, const QString &action)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId) return {};
    if (action == QStringLiteral("disconnect-and-direct"))
        return disconnectDefaultRole(roleId);
    static const QHash<QString, QString> methods{
        {QStringLiteral("connect"), QStringLiteral("ConnectRole")},
        {QStringLiteral("disconnect"), QStringLiteral("DisconnectRole")},
        {QStringLiteral("retry"), QStringLiteral("RetryRole")},
        {QStringLiteral("validate"), QStringLiteral("ValidateRole")},
        {QStringLiteral("rediscover"), QStringLiteral("RediscoverEndpoints")},
    };
    const QString method = methods.value(action);
    if (method.isEmpty()) return {};
    return sendMutation(method, {{QStringLiteral("role"), roleId}});
}

QString RealCoreClient::retryRole(const QString &roleId)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId || !role.availableActions.contains(QStringLiteral("retry")))
        return {};
    return sendMutation(QStringLiteral("RetryRole"), {{QStringLiteral("role"), roleId}});
}

QString RealCoreClient::validateRole(const QString &roleId)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId) return {};
    return sendMutation(QStringLiteral("ValidateRole"), {{QStringLiteral("role"), roleId}});
}

QString RealCoreClient::setRoleIpv6(const QString &roleId, bool enabled)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId) return {};
    return sendMutation(QStringLiteral("SetRoleIPv6"),
                        {{QStringLiteral("role"), roleId}, {QStringLiteral("enabled"), enabled}});
}

QString RealCoreClient::rediscoverEndpoints(const QString &roleId)
{
    const RoleSnapshot role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId) return {};
    return sendMutation(QStringLiteral("RediscoverEndpoints"), {{QStringLiteral("role"), roleId}});
}

void RealCoreClient::nextDemoScenario() {}

QString RealCoreClient::createTunnel(const QVariantMap &spec)
{
    m_commandMessage.clear();
    return sendMutation(QStringLiteral("CreateTunnel"),
                        {{QStringLiteral("tunnel"), QJsonObject::fromVariantMap(spec)}});
}

QString RealCoreClient::createProfile(const QString &name, const QStringList &roles)
{
    m_commandMessage.clear();
    // 09G-W2.3: the completion is request-scoped (commandFinished); the fixed
    // createprofile id and profileCreationFinished are gone.
    return sendMutation(QStringLiteral("CreateProfile"),
                        {{QStringLiteral("profile"), name.trimmed()},
                         {QStringLiteral("roles"), QJsonArray::fromStringList(roles)}});
}

QString RealCoreClient::setTunnelProfiles(const QString &name, const QStringList &profiles)
{
    // A blocked edit completes locally without changing authoritative role
    // membership; only a core snapshot may update that cache.
    if (!commandAllowed(commandClass(QStringLiteral("SetTunnelProfiles")))) {
        return blockedMutation(
            QStringLiteral("SetTunnelProfiles"),
            blockedReason(m_apiCompatible, m_authoritativeSnapshot, m_startupReady,
                          m_modeTransition, m_managedMode, m_routeAuthorityReady));
    }
    m_commandMessage.clear();
    // 09G-W2.4: no optimistic membership — the request carries the intent and
    // the authoritative snapshot (reply or subscription) is the only writer
    // of m_roleProfiles.
    return sendMutation(QStringLiteral("SetTunnelProfiles"),
                        {{QStringLiteral("role"), name},
                         {QStringLiteral("profiles"), QJsonArray::fromStringList(profiles)}});
}

QStringList RealCoreClient::profilesForRole(const QString &name) const
{
    return m_roleProfiles.value(name);
}

QVariantMap RealCoreClient::routingLists() const
{
    return m_routingLists;
}

QVariantList RealCoreClient::routingZones() const
{
    return m_routingZones;
}

QString RealCoreClient::bypassMode() const
{
    return m_bypassMode;
}

QStringList RealCoreClient::roleLabels() const
{
    return m_roleLabels;
}

QString RealCoreClient::setBypassMode(const QString &mode)
{
    m_commandMessage.clear();
    // The reply carries a message, not the stored rule: read the lists back so
    // the row shows what the core actually saved.
    m_resyncRoutingLists = true;
    return sendMutation(QStringLiteral("SetBypassMode"), {{QStringLiteral("mode"), mode}});
}

void RealCoreClient::refreshRoutingLists()
{
    sendReadRequest(QStringLiteral("GetRoutingLists"));
}

QString RealCoreClient::saveRoutingList(const QString &name, const QString &content)
{
    m_commandMessage.clear();
    m_resyncRoutingLists = true;
    return sendMutation(QStringLiteral("SetRoutingList"),
                        {{QStringLiteral("list"), name}, {QStringLiteral("content"), content}});
}

QString RealCoreClient::removeTunnel(const QString &name)
{
    m_commandMessage.clear();
    return sendMutation(QStringLiteral("RemoveTunnel"), {{QStringLiteral("role"), name}});
}

QString RealCoreClient::importTunnel(const QString &raw, const QString &name, const QString &profile)
{
    // 09G-W3.9: the core is the only import authority — the raw share text
    // travels verbatim and the client never parses it.
    //
    // The wire contract is the NESTED object `import` (api.go: Request.Import,
    // *ImportTunnelRequest). Flat raw/name/profile fields decode into nothing and
    // the core rejects the command with "import tunnel requires the import
    // payload" — which is exactly what the Layer-C semantic contract caught.
    const QJsonObject payload{
        {QStringLiteral("raw"), raw},
        {QStringLiteral("name"), name},
        {QStringLiteral("profile"), profile},
    };
    return sendMutation(QStringLiteral("ImportTunnel"),
                        {{QStringLiteral("import"), payload}});
}

QString RealCoreClient::createOpenConnectTunnel(const QVariantMap &form)
{
    // Same nested contract as the import: api.go reads Request.OpenConnect
    // (*OpenConnectTunnelRequest), not flat form fields.
    return sendMutation(QStringLiteral("CreateOpenConnectTunnel"),
                        {{QStringLiteral("openconnect"), QJsonObject::fromVariantMap(form)}});
}

QString RealCoreClient::setActiveProfile(const QString &name)
{
    if (name.isEmpty())
        return {};
    // A blocked switch must not touch the optimistic profile value: complete
    // the request locally before the local cache moves (roadmap §8.1).
    if (!commandAllowed(commandClass(QStringLiteral("SetActiveProfile")))) {
        return blockedMutation(
            QStringLiteral("SetActiveProfile"),
            blockedReason(m_apiCompatible, m_authoritativeSnapshot, m_startupReady,
                          m_modeTransition, m_managedMode, m_routeAuthorityReady));
    }
    // 09G-W2.4: no optimistic switch — the request carries the intent and
    // m_activeProfile changes only from the authoritative snapshot. The
    // request-scoped completion keeps the selector honest while the core
    // round-trips.
    return sendMutation(QStringLiteral("SetActiveProfile"),
                        {{QStringLiteral("profile"), name}});
}

QString RealCoreClient::setProfileDefault(const QString &profile, const QString &mode)
{
    if (profile.isEmpty() || mode.isEmpty())
        return {};
    // 09G-W4.8: no local preference change — the row follows the authoritative
    // profile_defaults of the next snapshot, exactly like the profile selector.
    return sendMutation(QStringLiteral("SetProfileDefault"),
                        {{QStringLiteral("profile"), profile}, {QStringLiteral("mode"), mode}});
}

QString RealCoreClient::renameProfile(const QString &from, const QString &to)
{
    if (from.isEmpty() || to.isEmpty())
        return {};
    return sendMutation(QStringLiteral("RenameProfile"),
                        {{QStringLiteral("profile"), from}, {QStringLiteral("new_profile"), to}});
}

QString RealCoreClient::removeProfile(const QString &name, const QString &fallback)
{
    if (name.isEmpty())
        return {};
    QJsonObject params{{QStringLiteral("profile"), name}};
    // The core requires a fallback ONLY for the active profile (it switches
    // first); an inactive removal must not carry one, so the request shape
    // states exactly what the operator chose.
    if (!fallback.isEmpty())
        params.insert(QStringLiteral("fallback_profile"), fallback);
    return sendMutation(QStringLiteral("RemoveProfile"), params);
}

QString RealCoreClient::disconnectDefaultRole(const QString &roleId)
{
    if (roleId.isEmpty())
        return {};
    return sendMutation(QStringLiteral("DisconnectDefaultRole"),
                        {{QStringLiteral("role"), roleId}});
}

QString RealCoreClient::updateRole(const QVariantMap &patch)
{
    if (patch.value(QStringLiteral("role")).toString().isEmpty())
        return {};
    // 09G-W5.4/W5.9: the patch travels as the explicit snake_case object the Go
    // core decodes (role_patch). The client never renames, reorders or fills in
    // fields: an omitted field means "leave unchanged" on the core side.
    return sendMutation(QStringLiteral("UpdateRole"),
                        {{QStringLiteral("role_patch"), QJsonObject::fromVariantMap(patch)}});
}

void RealCoreClient::connectToCore()
{
    uiLog(QStringLiteral("connect %1").arg(m_socketPath));
    if (socket->state() != QLocalSocket::UnconnectedState) return;
    m_coreState = QStringLiteral("Connecting");
    emit snapshotChanged();
    socket->connectToServer(m_socketPath);
}

void RealCoreClient::setDisconnected()
{
    m_coreState = QStringLiteral("Unavailable");
    m_connectionProblem = connectionProblemText(socket->lastProblem());
    // 09G-W2.3: a user-visible mutation that was in flight never completes on
    // a dead connection — fail every pending request (queued, so the slots
    // clear before the signals fire) and forget them.
    if (!m_pendingCommands.isEmpty()) {
        for (auto it = m_pendingCommands.constBegin(); it != m_pendingCommands.constEnd(); ++it) {
            emitCommandFinishedQueued(it.key(), it.value().method, false,
                                      QStringLiteral("core disconnected before command completed"));
        }
        m_pendingCommands.clear();
    }
    // The manager's revision counter restarts at 1 in every core process.
    // Keeping the pre-restart value here dropped every reconnected snapshot
    // until the new process caught up - the UI froze on the dead core's last
    // state (for example "Protected") for minutes after a service restart.
    m_revision = 0;
    m_roleSignature.clear();
    // Safety truth never survives the socket: the flags describe one core
    // connection, and a stale route_authority_ready=true must not keep
    // mutation enabled across a reconnect.
    m_apiCompatible = false;
    m_capabilities.clear();
    m_authoritativeSnapshot = false;
    m_startupReady = false;
    m_managedMode = false;
    m_modeGeneration = 0;
    m_activationIdFingerprint.clear();
    m_modeTransition = QStringLiteral("none");
    m_modeTransitionIdFingerprint.clear();
    m_routeAuthorityReady = false;
    m_routeAuthorityError.clear();
    // A pending resync can never complete now: the new core's revision
    // restarts at 1, and the gap detector requires m_revision != 0. Clear
    // the flag so the handshake GetSnapshot applies instead of being dropped.
    m_resyncPending = false;
    emit snapshotChanged();
    scheduleReconnect();
}

// 09G-W1.5: the first-run authorization finished successfully — dial now
// instead of waiting out the backoff. Abort only a non-connected stale
// socket; a live connection is left alone.
void RealCoreClient::reconnectNow()
{
    m_reconnectAttempt = 0;
    if (socket->state() != QLocalSocket::ConnectedState) {
        socket->abort();
    }
    connectToCore();
}

void RealCoreClient::scheduleReconnect()
{
    static constexpr int delays[] = {500, 1000, 2000, 5000, 10000};
    const int index = qMin(m_reconnectAttempt, static_cast<int>(std::size(delays) - 1));
    ++m_reconnectAttempt;
    QTimer::singleShot(delays[index], this, &RealCoreClient::connectToCore);
}

void RealCoreClient::sendHandshake()
{
    sendMessage({{QStringLiteral("version"), apiVersion},
                  {QStringLiteral("id"), QStringLiteral("handshake")},
                  {QStringLiteral("method"), QStringLiteral("Handshake")} });
}

void RealCoreClient::sendGetSnapshot(const QString &id)
{
    sendMessage({{QStringLiteral("version"), apiVersion},
                  {QStringLiteral("id"), id},
                  {QStringLiteral("method"), QStringLiteral("GetSnapshot")} });
}

void RealCoreClient::sendSubscribe()
{
    sendMessage({{QStringLiteral("version"), apiVersion},
                  {QStringLiteral("id"), QStringLiteral("subscribe")},
                  {QStringLiteral("method"), QStringLiteral("Subscribe")} });
}

void RealCoreClient::refreshDiagnostics()
{
    sendReadRequest(QStringLiteral("GetDiagnosticsSnapshot"));
}

QString RealCoreClient::setDiagnosticsCapture(bool enabled)
{
    // Guard before the trailing refresh: a blocked toggle must not send any
    // frame, including the diagnostics refresh that normally follows it.
    if (!commandAllowed(CommandClass::DiagnosticsMutate)) {
        return blockedMutation(
            QStringLiteral("SetDiagnosticsCapture"),
            blockedReason(m_apiCompatible, m_authoritativeSnapshot, m_startupReady,
                          m_modeTransition, m_managedMode, m_routeAuthorityReady));
    }
    // Set then refresh over the same connection: the core handles requests in
    // order, so the follow-up snapshot already reports the new switch.
    const QString id = sendMutation(QStringLiteral("SetDiagnosticsCapture"),
                                    QJsonObject{{QStringLiteral("enabled"), enabled}});
    refreshDiagnostics();
    return id;
}

void RealCoreClient::sendMessage(const QJsonObject &message)
{
    const QByteArray payload = QJsonDocument(message).toJson(QJsonDocument::Compact);
    if (payload.isEmpty() || payload.size() > 1024 * 1024 || socket->state() != QLocalSocket::ConnectedState)
        return;
    QByteArray frame(4, Qt::Uninitialized);
    const quint32 size = static_cast<quint32>(payload.size());
    frame[0] = static_cast<char>((size >> 24) & 0xff);
    frame[1] = static_cast<char>((size >> 16) & 0xff);
    frame[2] = static_cast<char>((size >> 8) & 0xff);
    frame[3] = static_cast<char>(size & 0xff);
    frame += payload;
    socket->write(frame);
    socket->flush();
}

void RealCoreClient::processIncomingMessage()
{
    m_buffer += socket->readAll();
    while (m_buffer.size() >= 4) {
        const quint32 size = (static_cast<quint8>(m_buffer[0]) << 24) |
                             (static_cast<quint8>(m_buffer[1]) << 16) |
                             (static_cast<quint8>(m_buffer[2]) << 8) |
                             static_cast<quint8>(m_buffer[3]);
        if (size == 0 || size > 1024 * 1024) {
            socket->abort();
            return;
        }
        if (m_buffer.size() < 4 + static_cast<int>(size)) return;
        const QByteArray payload = m_buffer.mid(4, size);
        m_buffer.remove(0, 4 + size);
        QJsonParseError parseError;
        const QJsonDocument document = QJsonDocument::fromJson(payload, &parseError);
        if (parseError.error != QJsonParseError::NoError || !document.isObject()) continue;
        const QJsonObject object = document.object();
        uiLog(QStringLiteral("recv %1").arg(QString::fromUtf8(payload)));
        if (object.contains(QStringLiteral("lists"))) {
            m_routingLists = object.value(QStringLiteral("lists")).toObject().toVariantMap();
            m_routingZones = object.value(QStringLiteral("zones")).toArray().toVariantList();
            m_bypassMode = object.value(QStringLiteral("bypass_mode")).toString(QStringLiteral("direct"));
            emit snapshotChanged();
        }
        if (object.contains(QStringLiteral("message"))) {
            m_commandMessage = object.value(QStringLiteral("message")).toString();
            emit snapshotChanged();
        }
        if (m_resyncRoutingLists && !object.contains(QStringLiteral("lists"))) {
            // The save answered with a message only: ask for the lists so the page shows what
            // the core actually stored.
            m_resyncRoutingLists = false;
            sendReadRequest(QStringLiteral("GetRoutingLists"));
        }
        if (object.contains(QStringLiteral("observers"))) {
            m_observers = object.value(QStringLiteral("observers")).toObject().toVariantMap();
            emit snapshotChanged();
        }
        if (object.contains(QStringLiteral("diagnostics"))) {
            m_diagnostics = object.value(QStringLiteral("diagnostics")).toObject().toVariantMap();
            emit snapshotChanged();
        }
        const int responseVersion = object.value(QStringLiteral("version")).toInt();
        if (responseVersion != 1 && responseVersion != apiVersion) continue;
        const QString id = object.value(QStringLiteral("id")).toString();
        if (id == QStringLiteral("handshake")) {
            // Validate the offered protocol window before declaring Connected
            // (roadmap §8): an incompatible core becomes an explicit state,
            // not an endless reconnect loop of identical negotiations.
            const int minVersion = object.value(QStringLiteral("min_version")).toInt(1);
            const int maxVersion = object.value(QStringLiteral("max_version")).toInt(0);
            if (apiVersion < minVersion || apiVersion > maxVersion) {
                m_apiCompatible = false;
                m_capabilities.clear();
                m_coreState = QStringLiteral("Incompatible");
                m_lastCommandError =
                    QStringLiteral("core API range %1..%2 does not support client API %3")
                        .arg(QString::number(minVersion), QString::number(maxVersion),
                             QString::number(apiVersion));
                uiLog(m_lastCommandError);
                emit snapshotChanged();
                continue;
            }
            m_apiCompatible = true;
            // A compatible handshake clears the transport problem: the
            // connection now describes a working core, not the last dial.
            m_connectionProblem = QStringLiteral("none");
            m_capabilities.clear();
            for (const QJsonValue &value : object.value(QStringLiteral("capabilities")).toArray())
                m_capabilities.append(value.toString());
            m_reconnectAttempt = 0;
            m_coreState = QStringLiteral("Connected");
            emit snapshotChanged();
            sendGetSnapshot();
            sendSubscribe();
            // The default-route rule lives beside the routing lists, not in the
            // snapshot: without this request the row would keep its initial
            // "direct" and claim a rule the core does not have.
            refreshRoutingLists();
        }
        // 09G-W2.3: only registered pending mutations complete; subscribe and
        // read responses never emit commandFinished.
        const auto pending = m_pendingCommands.constFind(id);
        const bool isPendingCompletion = pending != m_pendingCommands.constEnd();
        QString method;
        bool ok = false;
        QString message;
        QVariantMap fieldErrors;
        if (isPendingCompletion) {
            method = pending->method;
            m_pendingCommands.erase(pending);
            ok = object.value(QStringLiteral("ok")).toBool();
            message = object.value(QStringLiteral("message")).toString();
            const QJsonObject fields = object.value(QStringLiteral("field_errors")).toObject();
            for (auto it = fields.begin(); it != fields.end(); ++it)
                fieldErrors.insert(it.key(), it.value().toString());

            // Global diagnostics stay secondary state; the request-scoped
            // completion is the authority for the operation-local UI. The
            // globals update BEFORE the snapshot applies so one snapshotChanged
            // notification carries both (no duplicate revision for listeners).
            if (ok) {
                if (!message.isEmpty()) m_commandMessage = message;
                m_lastCommandError.clear();
            } else {
                const QJsonObject detail = object.value(QStringLiteral("error_detail")).toObject();
                const QJsonObject error = object.value(QStringLiteral("error")).toObject();
                message = detail.value(QStringLiteral("message")).toString(
                    error.value(QStringLiteral("message")).toString(
                        object.value(QStringLiteral("error")).toString(message)));
                m_lastCommandError = message;
            }
        } else if (!object.value(QStringLiteral("ok")).toBool()) {
            m_lastCommandError = object.value(QStringLiteral("error_detail")).toObject()
                                     .value(QStringLiteral("message"))
                                     .toString(object.value(QStringLiteral("error")).toString());
            emit snapshotChanged();
            continue;
        }

        // 09G-W2.3: the authoritative snapshot of this frame applies BEFORE
        // the mutation completion signal, so a form that receives a
        // successful completion can already resolve the new authoritative
        // state from Core.
        if (object.value(QStringLiteral("snapshot")).isObject())
            handleSnapshot(object.value(QStringLiteral("snapshot")).toObject(), id == QStringLiteral("subscribe"), id);
        else if (isPendingCompletion)
            emit snapshotChanged();

        if (isPendingCompletion)
            emit commandFinished(id, method, ok,
                                 ok ? message : m_lastCommandError, fieldErrors);
    }
}

void RealCoreClient::handleSnapshot(const QJsonObject &snapshot, bool streamed, const QString &requestId)
{
    const qulonglong nextRevision = snapshot.value(QStringLiteral("revision")).toVariant().toULongLong();
    // (AUD5, 2026-11-16 post-e7ec9c2 audit §6.3) Every subscription frame is a
    // complete snapshot, so a revision gap never makes a newer frame unusable.
    // A resync request is only a consistency probe: it clears the pending flag
    // when it answers, it never blocks the application of a newer full
    // snapshot, and a stale resync reply is dropped by the revision gate
    // below.
    if (requestId == QStringLiteral("resync"))
        m_resyncPending = false;
    // GetDiagnosticsSnapshot answers with a full Snapshot whose diagnostics
    // member carries the one-shot payload — at the CURRENT revision, which
    // the gate below would drop. Diagnostics are not revision-gated state:
    // map them first. Streamed snapshots update the same field.
    if (snapshot.value(QStringLiteral("diagnostics")).isObject()) {
        m_diagnostics = snapshot.value(QStringLiteral("diagnostics")).toObject().toVariantMap();
        emit snapshotChanged();
    }
    if (nextRevision == 0 || nextRevision <= m_revision) return;
    if (streamed && m_revision != 0 && nextRevision > m_revision + 1 && !m_resyncPending) {
        m_resyncPending = true;
        sendGetSnapshot(QStringLiteral("resync"));
        // No return: apply this full snapshot immediately. Blocking here used
        // to discard it and hold the client at the old revision until the
        // stale resync reply cleared the flag (the Windows ordering).
    }
    m_coreState = snapshot.value(QStringLiteral("core_state")).toString();
    m_activeProfile = snapshot.value(QStringLiteral("active_profile")).toString();
    m_profiles.clear();
    for (const QJsonValue &value : snapshot.value(QStringLiteral("profiles")).toArray()) {
        const QString profile = value.toString();
        if (!profile.isEmpty()) m_profiles.append(profile);
    }
    m_underlaySummary = snapshot.value(QStringLiteral("underlay_summary")).toString();
    const QJsonObject underlay = snapshot.value(QStringLiteral("underlay")).toObject();
    if (!underlay.isEmpty()) {
        m_underlay.clear();
        m_underlay.insert(QStringLiteral("epoch"), underlay.value(QStringLiteral("epoch")).toVariant());
        m_underlay.insert(QStringLiteral("available"), underlay.value(QStringLiteral("ipv4")).isObject() || underlay.value(QStringLiteral("ipv6")).isObject());
        m_underlaySummary = underlay.value(QStringLiteral("last_change_reason")).toString(m_underlaySummary);
    }
    m_aggregateState = snapshot.value(QStringLiteral("aggregate_state")).toString();
    m_leshySupported = snapshot.value(QStringLiteral("leshy_supported")).toBool(false);
    // Managed routing authority truth (D9/P0-UI1): the aggregate state alone
    // must never drive the safety presentation.
    m_startupReady = snapshot.value(QStringLiteral("startup_ready")).toBool(false);
    m_managedMode = snapshot.value(QStringLiteral("managed_mode")).toBool(false);
    m_modeGeneration = snapshot.value(QStringLiteral("mode_generation")).toVariant().toULongLong();
    m_activationIdFingerprint = snapshot.value(QStringLiteral("activation_id_fingerprint")).toString();
    m_modeTransition = snapshot.value(QStringLiteral("mode_transition")).toString();
    if (m_modeTransition.isEmpty()) m_modeTransition = QStringLiteral("none");
    m_modeTransitionIdFingerprint =
        snapshot.value(QStringLiteral("mode_transition_id_fingerprint")).toString();
    m_routeAuthorityReady = snapshot.value(QStringLiteral("route_authority_ready")).toBool(false);
    m_routeAuthorityError = snapshot.value(QStringLiteral("route_authority_error")).toString();
    // 09G-W4.8: the per-profile default preference and the live switch token.
    // Both are core truth; the UI renders them and never derives a preference
    // from the effective bypass owner.
    m_profileDefaults = snapshot.value(QStringLiteral("profile_defaults")).toObject().toVariantMap();
    const QJsonObject transition = snapshot.value(QStringLiteral("composition_transition")).toObject();
    m_compositionTransitionActive = transition.value(QStringLiteral("active")).toBool(false);
    m_compositionTransitionKind = transition.value(QStringLiteral("kind")).toString();
    m_compositionTransitionFrom = transition.value(QStringLiteral("from")).toString();
    m_compositionTransitionTo = transition.value(QStringLiteral("to")).toString();
    // 09G-W5.9: the in-flight role configuration update closes every mutation
    // gate through safeToMutate.
    m_roleConfigUpdate = snapshot.value(QStringLiteral("role_config_update")).toString();
    // 09G-W4.3: the snapshot carries the EFFECTIVE default owner, so the UI no
    // longer depends on a GetRoutingLists round-trip having happened. Before
    // this, a profile switch left m_bypassMode at the previous owner until some
    // unrelated lists read refreshed it.
    m_bypassMode = snapshot.value(QStringLiteral("bypass_mode")).toString(m_bypassMode);
    if (m_bypassMode.isEmpty()) m_bypassMode = QStringLiteral("direct");
    // The active profile's stable role ids and the connected subset, so the
    // default-route row binds to ids and never to a display label (09G-W4.8).
    m_activeProfileRoleIds.clear();
    m_activeProfileConnectedRoleIds.clear();
    for (const QJsonValue &value : snapshot.value(QStringLiteral("roles")).toArray()) {
        const QJsonObject role = value.toObject();
        const QString id = role.value(QStringLiteral("id")).toString();
        if (id.isEmpty()) continue;
        const QStringList profiles = role.value(QStringLiteral("profiles")).toVariant().toStringList();
        if (!profiles.isEmpty() && !profiles.contains(m_activeProfile)) continue;
        m_activeProfileRoleIds.append(id);
        const QString state = role.value(QStringLiteral("state")).toString();
        if (state != QStringLiteral("Stopped") && state != QStringLiteral("Failed"))
            m_activeProfileConnectedRoleIds.append(id);
    }
    // This snapshot completes the handshake on the current connection: the
    // channel becomes actionable here, and a transport error from the dead
    // previous connection is resolved. Streamed pushes take the same path for
    // state, but only this first authoritative fetch clears the error.
    m_authoritativeSnapshot = true;
    if (requestId == QStringLiteral("getsnapshot"))
        m_lastCommandError.clear();
    m_revision = nextRevision;
    updateModelFromSnapshot(snapshot);
    emit snapshotChanged();
}

void RealCoreClient::updateModelFromSnapshot(const QJsonObject &snapshot)
{
    QVector<RoleSnapshot> mapped;
    for (const QJsonValue &value : snapshot.value(QStringLiteral("roles")).toArray()) {
        const QJsonObject object = value.toObject();
        RoleSnapshot role;
        role.id = object.value(QStringLiteral("id")).toString();
        role.label = object.value(QStringLiteral("label")).toString();
        role.protocol = object.value(QStringLiteral("protocol")).toString();
        role.pid = object.value(QStringLiteral("pid")).toInt(-1);
        role.generation = object.value(QStringLiteral("generation")).toVariant().toULongLong();
        const QString rawState = object.value(QStringLiteral("state")).toString();
        role.state = snapshot.value(QStringLiteral("schema")).toInt(1) >= 2 ? rawState : displayState(rawState);
        role.stateText = displayState(rawState);
        role.lastError = object.value(QStringLiteral("reason")).toString();
        if (role.lastError.isEmpty()) role.lastError = QStringLiteral("—");
        const QJsonObject iface = object.value(QStringLiteral("interface")).toObject();
        role.interfaceName = iface.value(QStringLiteral("name")).toString();
        role.interfaceIndex = iface.value(QStringLiteral("ifindex")).toInt(-1);
        role.interfaceMtu = iface.value(QStringLiteral("mtu")).toInt(-1);
        const QJsonObject session = object.value(QStringLiteral("session")).toObject();
        role.sessionConnected = session.value(QStringLiteral("connected")).toBool(false);
        role.sessionRxBytes = session.value(QStringLiteral("rx_bytes")).toDouble(0);
        role.sessionTxBytes = session.value(QStringLiteral("tx_bytes")).toDouble(0);
        role.sessionEndpoint = session.value(QStringLiteral("endpoint")).toString();
        role.lastHandshakeAgeMs = session.contains(QStringLiteral("last_handshake_age_ms"))
            ? session.value(QStringLiteral("last_handshake_age_ms")).toVariant().toLongLong() : -1;
        role.routeReady = object.value(QStringLiteral("route_ready")).toBool(role.routeReady);
        // Independent per-family readiness (P0-UI2): never derived from
        // route_ready, which only means "at least one configured family works".
        const QJsonObject families = object.value(QStringLiteral("families")).toObject();
        const QJsonObject ipv4 = families.value(QStringLiteral("ipv4")).toObject();
        role.ipv4Configured = ipv4.value(QStringLiteral("configured")).toBool(false);
        role.ipv4Ready = ipv4.value(QStringLiteral("ready")).toBool(false);
        role.ipv4Reason = ipv4.value(QStringLiteral("reason")).toString();
        const QJsonObject ipv6 = families.value(QStringLiteral("ipv6")).toObject();
        role.ipv6Configured = ipv6.value(QStringLiteral("configured")).toBool(false);
        role.ipv6Ready = ipv6.value(QStringLiteral("ready")).toBool(false);
        role.ipv6Reason = ipv6.value(QStringLiteral("reason")).toString();
        // Managed selected-route counters (P0-UI3) pass through as the core
        // publishes them; diagnostics render the map, Home stays a summary.
        if (object.value(QStringLiteral("selected_routes")).isObject())
            role.selectedRoutes =
                object.value(QStringLiteral("selected_routes")).toObject().toVariantMap();
        role.desiredEnabled = object.value(QStringLiteral("desired_enabled")).toBool(false) || object.value(QStringLiteral("desired_state")).toString() == QStringLiteral("enabled");
        role.operation = object.value(QStringLiteral("operation")).toVariant().toULongLong();
        role.validatedUnderlayEpoch = object.value(QStringLiteral("validated_underlay_epoch")).toVariant().toULongLong();
        const QJsonObject endpoint = object.value(QStringLiteral("endpoint")).toObject();
        role.endpointState = endpoint.value(QStringLiteral("state")).toString(role.endpointState);
        role.endpointLastError = endpoint.value(QStringLiteral("last_error")).toString();
        role.appliedUnderlayEpoch = endpoint.value(QStringLiteral("applied_underlay_epoch")).toVariant().toULongLong();
        for (const QJsonValue &value : endpoint.value(QStringLiteral("configured")).toArray()) role.configuredEndpoints.append(value.toString());
        for (const QJsonValue &value : endpoint.value(QStringLiteral("live")).toArray()) role.liveEndpoints.append(value.toString());
        for (const QJsonValue &value : endpoint.value(QStringLiteral("resolved")).toArray()) role.resolvedEndpoints.append(value.toString());
        const QJsonObject publication = object.value(QStringLiteral("publication")).toObject();
        role.leshyPublished = publication.value(QStringLiteral("published")).toBool(role.leshyPublished);
        role.leshyZone = publication.value(QStringLiteral("zone")).toString();
        role.leshyIpv6 = object.value(QStringLiteral("leshy_ipv6")).toBool(true);
        const QJsonObject parking = object.value(QStringLiteral("parking")).toObject();
        role.parkingActive = parking.value(QStringLiteral("active")).toBool(false);
        role.parkedRoutes = parking.value(QStringLiteral("count")).toInt(role.parkedRoutes);
        for (const QJsonValue &value : parking.value(QStringLiteral("prefixes")).toArray())
            role.parkedPrefixes.append(value.toString());
        const QJsonObject recovery = object.value(QStringLiteral("recovery")).toObject();
        role.recoveryAction = recovery.value(QStringLiteral("step")).toString();
        role.recoveryReason = recovery.value(QStringLiteral("last_error")).toString();
        role.recoveryAttempt = recovery.value(QStringLiteral("attempt")).toInt(0);
        role.nextRetryAt = recovery.value(QStringLiteral("next_retry_at")).toString();
        const QJsonObject validation = object.value(QStringLiteral("validation")).toObject();
        role.validationState = validation.value(QStringLiteral("state")).toString();
        role.validationReason = validation.value(QStringLiteral("reason")).toString();
        // 09G-W5.3: the configured projection. A stopped role still has a
        // configured server/interface/address/MTU, so the sheet is populated
        // before anything is connected; the runtime fields stay separate.
        const QJsonObject configured = object.value(QStringLiteral("configured")).toObject();
        role.displayName = configured.value(QStringLiteral("display_name")).toString(role.label);
        role.configuredInterface = role.interfaceName;
        for (const QJsonValue &value : configured.value(QStringLiteral("address")).toArray())
            role.configuredAddresses.append(value.toString());
        role.configuredMtu = configured.value(QStringLiteral("mtu")).toInt(-1);
        if (configured.value(QStringLiteral("awg")).isObject()) {
            role.configuredProtocol = configured.value(QStringLiteral("awg")).toObject().toVariantMap();
        } else if (configured.value(QStringLiteral("vless")).isObject()) {
            role.configuredProtocol = configured.value(QStringLiteral("vless")).toObject().toVariantMap();
        } else if (configured.value(QStringLiteral("openconnect")).isObject()) {
            role.configuredProtocol = configured.value(QStringLiteral("openconnect")).toObject().toVariantMap();
        }
        // The normal settings surface shows the CONFIGURED endpoint; the live
        // session endpoint stays in sessionEndpoint for diagnostics.
        const QString configuredServer =
            role.configuredProtocol.value(QStringLiteral("endpoint")).toString();
        const QString configuredGateway =
            role.configuredProtocol.value(QStringLiteral("gateway")).toString();
        if (!configuredServer.isEmpty()) {
            role.server = configuredServer;
        } else if (!configuredGateway.isEmpty()) {
            role.server = configuredGateway;
        } else {
            role.server = role.sessionEndpoint.isEmpty() ? QStringLiteral("—") : role.sessionEndpoint;
        }
        for (const QJsonValue &action : object.value(QStringLiteral("available_actions")).toArray())
            role.availableActions.append(action.toString());
        mapped.append(role);
    }
    // Membership is authoritative when published by the core.
    // 09G-W3.10: after the live role lifecycle every persisted role is part
    // of the running composition, so the snapshot's membership IS the whole
    // membership map — the merge-retention fallback for roles absent from
    // the running snapshot is gone.
    QHash<QString, QStringList> snapshotMembership;
    for (const QJsonValue &value : snapshot.value(QStringLiteral("roles")).toArray()) {
        const QJsonObject role = value.toObject();
        if (!role.value(QStringLiteral("profiles")).isArray()) continue;
        QStringList memberships;
        for (const QJsonValue &profile : role.value(QStringLiteral("profiles")).toArray())
            memberships.append(profile.toString());
        // The membership map is keyed by the stable role id (the UI looks
        // membership up by id, never by the display label).
        snapshotMembership.insert(role.value(QStringLiteral("id")).toString(), memberships);
    }
    m_roleProfiles = snapshotMembership;

    m_roleLabels.clear();
    for (const RoleSnapshot &entry : mapped)
        m_roleLabels.append(entry.label);

    // Rebuild the visible model only when the rendered content changed.
    const QString signature = snapshotSignature(std::move(mapped));
    if (signature != m_roleSignature) {
        m_roleSignature = signature;
        m_roles.setRoles(std::move(mapped));
        uiLog(QStringLiteral("model rebuild roles=%1").arg(m_roles.rowCount()));
    }
}
