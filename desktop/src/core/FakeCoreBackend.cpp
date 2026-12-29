#include "core/FakeCoreBackend.h"

#include <QRegularExpression>
#include <QSysInfo>
#include <QTimer>

namespace {
// Core-reported capability list for a role in a given state. The UI must hide or
// disable actions based on this list instead of guessing from the state string.
QStringList actionsForState(const QString &state)
{
    if (state == QStringLiteral("Stopped"))
        return {QStringLiteral("connect")};
    if (state == QStringLiteral("Unsupported"))
        return {};
    if (state == QStringLiteral("Connecting") || state == QStringLiteral("Disconnecting"))
        return {};
    // Ready / Recovering / Failed / WaitingForUnderlay all allow recovery.
    if (state == QStringLiteral("Ready"))
        return {QStringLiteral("disconnect"), QStringLiteral("retry")};
    return {QStringLiteral("retry"), QStringLiteral("disconnect")};
}

RoleSnapshot withActions(RoleSnapshot role)
{
    role.availableActions = actionsForState(role.state);
    // NOTE: the caller marks the effective default owner after this helper runs
    // (FakeCoreBackend::applyScenario/roleActionByName), because the owner is
    // backend state, not role state.
    const bool ready = role.state == QStringLiteral("Ready");
    role.routeReady = ready;
    role.interfaceIndex = 5;
    role.interfaceMtu = 1420;
    // A role is its tunnel plus its own list; the first two roles mirror the shipped zones.

    role.leshyPublished = role.leshyPublished && ready;
    // A role is its tunnel plus its own list, and the list is named after the role.
    role.leshyZone = role.label;
    role.sessionConnected = ready;
    if (role.sessionEndpoint.isEmpty())
        role.sessionEndpoint = role.server;
    if (role.configuredEndpoints.isEmpty())
        role.configuredEndpoints = {QStringLiteral("203.0.113.10"), QStringLiteral("203.0.113.11")};
    if (role.liveEndpoints.isEmpty() && ready)
        role.liveEndpoints = {QStringLiteral("203.0.113.10")};
    // Family truth mirrors the core contract: IPv4 is configured on this fake
    // interface and its readiness follows the role state; IPv6 is configured
    // only when the role policy enables it (leshyIpv6) and ready only when
    // the role is up. One family never implies the other, and neither is
    // derived from anything but the role's own readiness.
    role.ipv4Configured = true;
    role.ipv4Ready = ready;
    if (!role.ipv6Configured)
        role.ipv6Configured = role.leshyIpv6;
    role.ipv6Ready = role.ipv6Configured && ready;
    role.ipv6Reason = (role.ipv6Configured && !role.ipv6Ready)
                          ? QStringLiteral("IPv6 route pending") : QString();
    // Managed selected-route counters stay empty unless a scenario or test
    // provides them; the local-mode core publishes no such map.
    return role;
}

RoleSnapshot primaryRole()
{
    return withActions({
        .id = QStringLiteral("primary"),
        .label = QStringLiteral("Primary"),
        .protocol = QStringLiteral("AmneziaWG"),
        .server = QStringLiteral("NL · Amsterdam"),
        .state = QStringLiteral("Stopped"),
        .stateText = QStringLiteral("Stopped"),
        .interfaceName = QStringLiteral("amn0"),
        .underlay = QStringLiteral("wlan0 via 192.168.1.1"),
        .endpointState = QStringLiteral("ready"),
        .leshyPublished = false,
        .parkedRoutes = 0,
        .lastRecovery = QStringLiteral("—"),
        .lastError = QStringLiteral("—"),
        .lastHandshakeAgeMs = -1,
        .resolvedEndpoints = {QStringLiteral("203.0.113.10:51820")},
        .endpointLastError = QString(),
        .appliedUnderlayEpoch = 42,
        .parkedPrefixes = {},
        .pid = 4242,
        .generation = 7
    });
}

RoleSnapshot secondaryRole()
{
    return withActions({
        .id = QStringLiteral("secondary"),
        .label = QStringLiteral("Secondary"),
        .protocol = QStringLiteral("Xray"),
        .server = QStringLiteral("DE · Frankfurt"),
        .state = QStringLiteral("Stopped"),
        .stateText = QStringLiteral("Stopped"),
        .interfaceName = QStringLiteral("tun0"),
        .underlay = QStringLiteral("wlan0 via 192.168.1.1"),
        .endpointState = QStringLiteral("ready"),
        .leshyPublished = false,
        .parkedRoutes = 0,
        .lastRecovery = QStringLiteral("—"),
        .lastError = QStringLiteral("—")
    });
}
}

FakeCoreBackend::FakeCoreBackend(QObject *parent)
    : CoreBackend(parent)
{
    m_roles.setRoles({primaryRole(), secondaryRole()});
    // The fake publishes memberships like the core snapshot does; without them every
    // role would look unknown and the profile filter would show it everywhere.
    // 09G-W2.5: the fake's membership map is keyed by the stable role id,
    // like the real client's authoritative map.
    for (int row = 0; row < m_roles.rowCount(); ++row)
        m_roleProfiles[m_roles.roleAt(row).id] = m_profiles;
    // 09G-W5.3: the configured projection exists from the first snapshot, so a
    // STOPPED role still shows its server/interface/address/MTU.
    for (int row = 0; row < m_roles.rowCount(); ++row) {
        auto role = m_roles.roleAt(row);
        fillConfiguredProjection(role);
        m_roles.updateRole(row, role);
    }
}

QString FakeCoreBackend::platformName() const
{
#if defined(Q_OS_WIN)
    return QStringLiteral("windows");
#elif defined(Q_OS_MACOS)
    return QStringLiteral("macos");
#else
    return QStringLiteral("linux");
#endif
}

QVariantMap FakeCoreBackend::underlay() const
{
    return {{QStringLiteral("available"), m_underlaySummary != QStringLiteral("Physical network unavailable")},
            {QStringLiteral("summary"), m_underlaySummary},
            // The real client publishes the live epoch (RealCoreClient parses
            // snapshot.underlay.epoch); the fake mirrors it so the role drawer
            // can compare validated vs current epochs.
            {QStringLiteral("epoch"), 42}};
}

QVariantMap FakeCoreBackend::observers() const
{
    return {{QStringLiteral("netlink_healthy"), true},
            {QStringLiteral("underlay_converger_healthy"), true},
            {QStringLiteral("sleep_healthy"), true},
            {QStringLiteral("networkmanager_healthy"), true}};
}

QString FakeCoreBackend::setDiagnosticsCapture(bool enabled)
{
    m_captureEnabled = enabled;
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("SetDiagnosticsCapture"), true,
                              QStringLiteral("capture %1 (simulated)")
                                  .arg(enabled ? QStringLiteral("enabled")
                                               : QStringLiteral("disabled")));
    return id;
}

QVariantMap FakeCoreBackend::diagnostics() const
{
    return {{QStringLiteral("core_version"), QStringLiteral("fake-1.0.0")},
            {QStringLiteral("protocol_version"), QStringLiteral("1")},
            {QStringLiteral("platform"), platformName()},
            {QStringLiteral("socket_path"), QStringLiteral("fake://core.sock")},
            // Same nested shape as the real core publishes (P1-UI2): a map of
            // interface name to {present, managed}, not a flat string.
            {QStringLiteral("managed_interfaces"), QVariantMap{
                 {QStringLiteral("kk-primary0"), QVariantMap{{QStringLiteral("present"), true},
                                                             {QStringLiteral("managed"), true}}}}},
            {QStringLiteral("desired_state_status"), QStringLiteral("restored")},
            {QStringLiteral("capture"), QVariantMap{
                 {QStringLiteral("enabled"), m_captureEnabled},
                 {QStringLiteral("directory"), QStringLiteral("/var/lib/kikimora/core/diagnostics")},
                 {QStringLiteral("bytes"), 0}}}};
}

bool FakeCoreBackend::leshySupported() const
{
    // The real leshyPlatformSupported() covers linux, darwin and windows; the
    // fake must not encode an obsolete capability matrix (P1-UI3).
    return true;
}

// --- Safety policy: identical truth tables to RealCoreClient (roadmap §8) ---

bool FakeCoreBackend::commandChannelReady() const
{
    return m_apiCompatible && m_authoritativeSnapshot && m_startupReady &&
           m_modeTransition == QStringLiteral("none");
}

bool FakeCoreBackend::safeToMutate() const
{
    // 09G-W4.8: a profile switch owns the composition while it runs; the core
    // rejects every other policy mutation, so the UI must not offer one.
    if (m_transitionActive) return false;
    return commandChannelReady() && (!m_managedMode || m_routeAuthorityReady);
}

bool FakeCoreBackend::diagnosticsMutable() const
{
    return m_apiCompatible && m_startupReady && m_modeTransition == QStringLiteral("none");
}

bool FakeCoreBackend::refuseIfMutationBlocked(const QString &method)
{
    if (safeToMutate()) return false;
    QString reason;
    if (!m_apiCompatible)
        reason = QStringLiteral("the core API is not compatible");
    else if (!m_authoritativeSnapshot || !m_startupReady)
        reason = QStringLiteral("the core has not finished starting");
    else if (m_modeTransition != QStringLiteral("none"))
        reason = QStringLiteral("a mode transition is in progress");
    else
        reason = QStringLiteral("routing authority is unavailable");
    m_lastCommandError = QStringLiteral("%1 blocked: %2").arg(method, reason);
    bumpRevision();
    return true;
}

bool FakeCoreBackend::refuseIfDisconnectBlocked(const QString &method)
{
    if (safeToDisconnect()) return false;
    m_lastCommandError = QStringLiteral("%1 blocked: the core is not connected").arg(method);
    bumpRevision();
    return true;
}

void FakeCoreBackend::setApiCompatible(bool compatible)
{
    m_apiCompatible = compatible;
    if (!compatible) {
        // Mirror the real disconnect semantics: no capability state survives.
        m_coreState = QStringLiteral("Incompatible");
        m_authoritativeSnapshot = false;
        m_startupReady = false;
        m_lastCommandError = QStringLiteral("core API range does not support client API 3");
    } else {
        m_coreState = QStringLiteral("Ready");
        m_authoritativeSnapshot = true;
        m_startupReady = true;
        m_lastCommandError.clear();
    }
    bumpRevision();
}

void FakeCoreBackend::setStartupReady(bool ready)
{
    m_startupReady = ready;
    bumpRevision();
}

void FakeCoreBackend::setManagedAuthority(bool managed, bool authorityReady)
{
    m_managedMode = managed;
    m_routeAuthorityReady = authorityReady;
    if (managed && m_modeGeneration == 0)
        m_modeGeneration = 3;
    bumpRevision();
}

void FakeCoreBackend::setModeTransition(const QString &phase, const QString &fingerprint)
{
    m_modeTransition = phase.isEmpty() ? QStringLiteral("none") : phase;
    m_modeTransitionIdFingerprint = fingerprint;
    bumpRevision();
}

void FakeCoreBackend::setRouteAuthorityError(const QString &error)
{
    m_routeAuthorityError = error;
    bumpRevision();
}

QString FakeCoreBackend::aggregateStateText() const
{
    // Same never-Protected-during-authority-loss rule as RealCoreClient so
    // the QML text cannot tell the backends apart (roadmap §10.1).
    if (m_managedMode && !m_routeAuthorityReady)
        return QStringLiteral("Routing authority lost");
    if (m_aggregateState == QStringLiteral("Ready")) return QStringLiteral("Protected");
    if (m_aggregateState == QStringLiteral("Connecting")) return QStringLiteral("Connecting all tunnels…");
    if (m_aggregateState == QStringLiteral("Disconnecting")) return QStringLiteral("Disconnecting…");
    if (m_aggregateState == QStringLiteral("Recovering")) return QStringLiteral("Partially protected · recovering");
    if (m_aggregateState == QStringLiteral("PartiallyReady")) return QStringLiteral("Partially protected");
    if (m_aggregateState == QStringLiteral("WaitingForUnderlay")) return QStringLiteral("Waiting for physical network");
    if (m_aggregateState == QStringLiteral("Failed") || m_aggregateState == QStringLiteral("Degraded"))
        return QStringLiteral("Protection degraded");
    return QStringLiteral("Not connected");
}

QString FakeCoreBackend::aggregateActionText() const
{
    return m_aggregateState.isEmpty() || m_aggregateState == QStringLiteral("Stopped") ||
                   m_aggregateState == QStringLiteral("Failed")
               ? QStringLiteral("CONNECT")
               : QStringLiteral("DISCONNECT");
}

void FakeCoreBackend::updateAggregateState()
{
    bool anyDesired = false;
    bool allDesiredReady = true;
    int readyDesired = 0;
    bool waiting = false;
    bool recovering = false;
    bool failed = false;
    QString fallback = QStringLiteral("Stopped");
    for (int i = 0; i < m_roles.rowCount(); ++i) {
        const RoleSnapshot role = m_roles.roleAt(i);
        if (role.desiredEnabled) {
            anyDesired = true;
            if (role.state == QStringLiteral("Ready"))
                ++readyDesired;
            else
                allDesiredReady = false;
        }
        waiting = waiting || role.state == QStringLiteral("WaitingForUnderlay");
        recovering = recovering || role.state == QStringLiteral("Recovering");
        failed = failed || role.state == QStringLiteral("Failed");
        if (role.state != QStringLiteral("Stopped") && role.state != QStringLiteral("Failed"))
            fallback = QStringLiteral("Connecting");
        if (role.state == QStringLiteral("Recovering"))
            fallback = QStringLiteral("Recovering");
    }

    if (anyDesired && allDesiredReady)
        m_aggregateState = QStringLiteral("Ready");
    else if (recovering)
        m_aggregateState = QStringLiteral("Recovering");
    else if (waiting)
        m_aggregateState = QStringLiteral("WaitingForUnderlay");
    else if (readyDesired > 0)
        m_aggregateState = QStringLiteral("PartiallyReady");
    else if (failed)
        m_aggregateState = QStringLiteral("Failed");
    else
        m_aggregateState = fallback;
}

QString FakeCoreBackend::nextRequestId()
{
    // 09G-W2.3: monotonically increasing ids; the completion is queued so QML
    // owns the id before the signal fires.
    return QStringLiteral("fake-%1").arg(++m_requestCounter);
}

QString FakeCoreBackend::toggleAll()
{
    return aggregateActionText() == QStringLiteral("DISCONNECT") ? disconnectAll() : connectAll();
}

QString FakeCoreBackend::connectAll()
{
    if (refuseIfMutationBlocked(QStringLiteral("ConnectAll"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("ConnectAll"), false, m_lastCommandError);
        return id;
    }
    m_scenario = 0;
    for (int i = 0; i < m_roles.rowCount(); ++i) {
        auto role = m_roles.roleAt(i);
        role.desiredEnabled = true;
        role.state = QStringLiteral("Connecting");
        role.stateText = QStringLiteral("Connecting");
        role.lastError = QStringLiteral("—");
        m_roles.updateRole(i, withActions(role));
    }
    updateAggregateState();
    bumpRevision();
    QTimer::singleShot(850, this, &FakeCoreBackend::finishConnectAll);
    return nextRequestId();
}

void FakeCoreBackend::finishConnectAll()
{
    for (int i = 0; i < m_roles.rowCount(); ++i) {
        auto role = m_roles.roleAt(i);
        role.desiredEnabled = true;
        role.state = QStringLiteral("Ready");
        role.stateText = QStringLiteral("Ready");
        role.leshyPublished = leshySupported();
        role.parkedRoutes = 0;
        role.lastRecovery = QStringLiteral("Initial connect");
        m_roles.updateRole(i, withActions(role));
    }
    updateAggregateState();
    bumpRevision();
}

QString FakeCoreBackend::disconnectAll()
{
    if (refuseIfDisconnectBlocked(QStringLiteral("DisconnectAll"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("DisconnectAll"), false, m_lastCommandError);
        return id;
    }
    for (int i = 0; i < m_roles.rowCount(); ++i) {
        auto role = m_roles.roleAt(i);
        role.desiredEnabled = false;
        role.state = QStringLiteral("Disconnecting");
        role.stateText = QStringLiteral("Disconnecting");
        role.leshyPublished = false;
        m_roles.updateRole(i, withActions(role));
    }
    m_aggregateState = QStringLiteral("Disconnecting");
    bumpRevision();
    QTimer::singleShot(600, this, &FakeCoreBackend::finishDisconnectAll);
    return nextRequestId();
}

void FakeCoreBackend::finishDisconnectAll()
{
    for (int i = 0; i < m_roles.rowCount(); ++i) {
        auto role = m_roles.roleAt(i);
        role.desiredEnabled = false;
        role.state = QStringLiteral("Stopped");
        role.stateText = QStringLiteral("Stopped");
        role.leshyPublished = false;
        role.parkedRoutes = 0;
        m_roles.updateRole(i, withActions(role));
    }
    syncDefaultOwnerActions();
    updateAggregateState();
    bumpRevision();
}

// 09G-W4.7: the effective default owner advertises the valid composite action
// instead of the bare disconnect the core is guaranteed to reject.
QString FakeCoreBackend::updateRole(const QVariantMap &patch)
{
    const QString roleId = patch.value(QStringLiteral("role")).toString();
    const int row = m_roles.rowForId(roleId);
    if (roleId.isEmpty() || row < 0) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("UpdateRole"), false,
                                  QStringLiteral("unknown role %1").arg(roleId));
        return id;
    }
    if (refuseIfMutationBlocked(QStringLiteral("UpdateRole"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("UpdateRole"), false, m_lastCommandError);
        return id;
    }
    // The fake mirrors the core's fail-closed validation for the fields the UI
    // actually sends, so a form bug is visible in the UI tests.
    QVariantMap fieldErrors;
    auto role = m_roles.roleAt(row);
    if (patch.contains(QStringLiteral("display_name"))) {
        const QString value = patch.value(QStringLiteral("display_name")).toString();
        if (!value.isEmpty() && value.trimmed() != value)
            fieldErrors.insert(QStringLiteral("display_name"),
                               QStringLiteral("display name must not start or end with whitespace"));
        else
            role.label = value.isEmpty() ? role.id : value;
    }
    if (patch.contains(QStringLiteral("mtu"))) {
        const int mtu = patch.value(QStringLiteral("mtu")).toInt();
        if (mtu < 576 || mtu > 9000)
            fieldErrors.insert(QStringLiteral("mtu"), QStringLiteral("mtu must be in range 576..9000"));
        else
            role.configuredMtu = mtu;
    }
    if (patch.contains(QStringLiteral("address"))) {
        const QStringList addresses = patch.value(QStringLiteral("address")).toStringList();
        if (addresses.isEmpty())
            fieldErrors.insert(QStringLiteral("address"), QStringLiteral("a role needs at least one address"));
        else
            role.configuredAddresses = addresses;
    }
    QVariantMap protocol = role.configuredProtocol;
    if (patch.contains(QStringLiteral("awg"))) {
        const QVariantMap awg = patch.value(QStringLiteral("awg")).toMap();
        if (awg.contains(QStringLiteral("endpoint")))
            protocol.insert(QStringLiteral("endpoint"), awg.value(QStringLiteral("endpoint")));
        if (awg.contains(QStringLiteral("private_key")))
            protocol.insert(QStringLiteral("private_key_set"), true);
        if (awg.value(QStringLiteral("clear_preshared_key")).toBool())
            protocol.insert(QStringLiteral("preshared_key_set"), false);
    }
    if (patch.contains(QStringLiteral("openconnect"))) {
        const QVariantMap oc = patch.value(QStringLiteral("openconnect")).toMap();
        if (oc.contains(QStringLiteral("gateway")))
            protocol.insert(QStringLiteral("gateway"), oc.value(QStringLiteral("gateway")));
        if (oc.contains(QStringLiteral("secret")))
            protocol.insert(QStringLiteral("secret_configured"), true);
    }
    role.configuredProtocol = protocol;
    if (protocol.contains(QStringLiteral("endpoint")))
        role.server = protocol.value(QStringLiteral("endpoint")).toString();
    else if (protocol.contains(QStringLiteral("gateway")))
        role.server = protocol.value(QStringLiteral("gateway")).toString();
    role.displayName = role.label;
    m_roles.updateRole(row, role);
    syncDefaultOwnerActions();

    const QString id = nextRequestId();
    if (!fieldErrors.isEmpty()) {
        // The core's rejection names the invalid fields and leaves the previous
        // configuration in place; the completion carries the same detail.
        QStringList details;
        for (auto it = fieldErrors.begin(); it != fieldErrors.end(); ++it)
            details.append(QStringLiteral("%1: %2").arg(it.key(), it.value().toString()));
        m_lastCommandError = QStringLiteral("role %1: %2").arg(roleId, details.join(QStringLiteral("; ")));
        bumpRevision();
        emitCommandFinishedQueued(id, QStringLiteral("UpdateRole"), false, m_lastCommandError,
                                  fieldErrors);
        return id;
    }
    m_commandMessage = QStringLiteral("role %1 configuration applied (simulated)").arg(roleId);
    bumpRevision();
    emitCommandFinishedQueued(id, QStringLiteral("UpdateRole"), true, m_commandMessage);
    return id;
}

void FakeCoreBackend::syncDefaultOwnerActions()
{
    // 09G-W5.3: every fake role publishes its configured projection here, which
    // runs after every scenario and every role action.
    for (int row = 0; row < m_roles.rowCount(); ++row) {
        auto role = m_roles.roleAt(row);
        const QVariantMap protocol = role.configuredProtocol;
        fillConfiguredProjection(role);
        if (!protocol.isEmpty())
            role.configuredProtocol = protocol;
        m_roles.updateRole(row, role);
    }
    for (int row = 0; row < m_roles.rowCount(); ++row) {
        auto role = m_roles.roleAt(row);
        QStringList actions;
        for (const QString &action : role.availableActions) {
            if (action == QStringLiteral("disconnect") && role.id == m_bypassMode && m_bypassMode != QStringLiteral("direct"))
                actions.append(QStringLiteral("disconnect-and-direct"));
            else
                actions.append(action);
        }
        if (role.id == m_bypassMode && m_bypassMode != QStringLiteral("direct")
            && !actions.contains(QStringLiteral("disconnect-and-direct")))
            actions.append(QStringLiteral("disconnect-and-direct"));
        if (role.availableActions != actions) {
            role.availableActions = actions;
            m_roles.updateRole(row, role);
        }
    }
}

QString FakeCoreBackend::roleAction(const QString &roleId)
{
    const auto role = m_roles.roleAt(m_roles.rowForId(roleId));
    if (role.id != roleId)
        return {};
    return roleActionByName(roleId, role.availableActions.isEmpty()
                              ? (role.state == QStringLiteral("Stopped") ? QStringLiteral("connect")
                                                                         : QStringLiteral("disconnect"))
                              : role.availableActions.first());
}

QString FakeCoreBackend::roleActionByName(const QString &roleId, const QString &action)
{
    const int row = m_roles.rowForId(roleId);
    auto role = m_roles.roleAt(row);
    if (role.id != roleId)
        return {};
    if (action == QStringLiteral("disconnect-and-direct")) {
        // 09G-W4.7: the composite action requires the stricter mutation gate,
        // because it changes the default-route policy before disconnecting.
        return disconnectDefaultRole(roleId);
    }
    if (action == QStringLiteral("disconnect")) {
        if (refuseIfDisconnectBlocked(QStringLiteral("DisconnectRole"))) return roleId;
    } else if (action == QStringLiteral("connect") || action == QStringLiteral("retry")
               || action == QStringLiteral("validate") || action == QStringLiteral("rediscover")) {
        if (refuseIfMutationBlocked(QStringLiteral("ConnectRole"))) return roleId;
    }

    bool changed = true;
    if (action == QStringLiteral("connect")) {
        role.desiredEnabled = true;
        role.state = QStringLiteral("Ready");
        role.stateText = QStringLiteral("Ready");
        role.leshyPublished = leshySupported();
        role.parkedRoutes = 0;
        role.lastRecovery = QStringLiteral("Manual per-role connect");
        role.lastError = QStringLiteral("—");
    } else if (action == QStringLiteral("disconnect")) {
        role.desiredEnabled = false;
        role.state = QStringLiteral("Stopped");
        role.stateText = QStringLiteral("Stopped");
        role.leshyPublished = false;
        role.parkedRoutes = 0;
        role.lastRecovery = QStringLiteral("Manual per-role disconnect");
    } else if (action == QStringLiteral("retry")) {
        role.desiredEnabled = true;
        role.state = QStringLiteral("Ready");
        role.stateText = QStringLiteral("Ready");
        role.leshyPublished = leshySupported();
        role.lastRecovery = QStringLiteral("Manual retry");
        role.lastError = QStringLiteral("—");
    } else if (action == QStringLiteral("validate")) {
        role.validationState = QStringLiteral("validated");
        role.validatedUnderlayEpoch = role.validatedUnderlayEpoch == 0 ? 1 : role.validatedUnderlayEpoch;
        role.lastRecovery = QStringLiteral("Manual validation");
    } else if (action == QStringLiteral("rediscover")) {
        role.endpointState = QStringLiteral("ready");
        role.lastRecovery = QStringLiteral("Manual endpoint rediscovery");
    } else {
        changed = false;
    }

    if (!changed)
        return roleId;

    m_roles.updateRole(row, withActions(role));
    updateAggregateState();
    bumpRevision();
    return roleId;
}

void FakeCoreBackend::nextDemoScenario()
{
    m_scenario = (m_scenario + 1) % fixtureCount;
    applyScenario(m_scenario);
}

QString FakeCoreBackend::setActiveProfile(const QString &name)
{
    if (!m_profiles.contains(name) || m_activeProfile == name)
        return nextRequestId();
    if (refuseIfMutationBlocked(QStringLiteral("SetActiveProfile"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("SetActiveProfile"), false, m_lastCommandError);
        return id;
    }
    m_activeProfile = name;
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("SetActiveProfile"), true,
                              QStringLiteral("active profile: %1 (simulated)").arg(name));
    return id;
}

// 09G-W4.8: the active profile's roles as stable ids, plus the connected
// subset the active profile may use as its default route.
QStringList FakeCoreBackend::activeProfileRoleIds() const
{
    QStringList ids;
    for (int row = 0; row < m_roles.rowCount(); ++row) {
        const auto role = m_roles.roleAt(row);
        if (role.id.isEmpty()) continue;
        const QStringList membership = m_roleProfiles.value(role.id);
        if (!membership.isEmpty() && !membership.contains(m_activeProfile)) continue;
        ids.append(role.id);
    }
    return ids;
}

QStringList FakeCoreBackend::activeProfileConnectedRoleIds() const
{
    QStringList ids;
    for (int row = 0; row < m_roles.rowCount(); ++row) {
        const auto role = m_roles.roleAt(row);
        if (role.id.isEmpty()) continue;
        const QStringList membership = m_roleProfiles.value(role.id);
        if (!membership.isEmpty() && !membership.contains(m_activeProfile)) continue;
        if (role.state == QStringLiteral("Stopped") || role.state == QStringLiteral("Failed"))
            continue;
        ids.append(role.id);
    }
    return ids;
}

// 09G-W5.3: the fake mirrors the core's configured projection so the UI can be
// tested against a STOPPED role that still shows its server/interface/MTU.
void FakeCoreBackend::fillConfiguredProjection(RoleSnapshot &role) const
{
    role.displayName = role.label;
    role.configuredInterface = role.interfaceName;
    // The projection is seeded once; an edit (UpdateRole) then owns the values,
    // so a later snapshot must not silently revert them.
    if (role.configuredAddresses.isEmpty())
        role.configuredAddresses = {QStringLiteral("10.8.0.2/32")};
    if (role.configuredMtu <= 0)
        role.configuredMtu = 1380;
    role.configuredProtocol = {
        {QStringLiteral("endpoint"), role.server},
        {QStringLiteral("peer_public_key"), QStringLiteral("peer-key")},
        {QStringLiteral("private_key_set"), true},
        {QStringLiteral("preshared_key_set"), false},
        {QStringLiteral("allowed_ips"), QStringList{QStringLiteral("0.0.0.0/0")}},
        {QStringLiteral("persistent_keepalive"), 25},
    };
}

QString FakeCoreBackend::setProfileDefault(const QString &profile, const QString &mode)
{
    const QString target = mode.isEmpty() ? QStringLiteral("direct") : mode;
    if (refuseIfMutationBlocked(QStringLiteral("SetProfileDefault"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("SetProfileDefault"), false, m_lastCommandError);
        return id;
    }
    if (!m_profiles.contains(profile)) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("SetProfileDefault"), false,
                                  QStringLiteral("profile %1 does not exist").arg(profile));
        return id;
    }
    // The core's rule, mirrored: the ACTIVE profile commits the effective
    // owner and therefore needs the role connected; an INACTIVE profile stores
    // a future preference even for a disconnected role.
    const bool active = profile == m_activeProfile;
    if (target != QStringLiteral("direct")) {
        const int row = m_roles.rowForId(target);
        if (row < 0 || m_roles.roleAt(row).id != target) {
            const QString id = nextRequestId();
            emitCommandFinishedQueued(id, QStringLiteral("SetProfileDefault"), false,
                                      QStringLiteral("unknown role %1").arg(target));
            return id;
        }
        if (active && m_roles.roleAt(row).state == QStringLiteral("Stopped")) {
            const QString id = nextRequestId();
            emitCommandFinishedQueued(id, QStringLiteral("SetProfileDefault"), false,
                                      QStringLiteral("role %1 is disconnected; connect it before making it the global default route").arg(target));
            return id;
        }
    }
    m_profileDefaults.insert(profile, target);
    if (active)
        m_bypassMode = target;
    m_commandMessage = QStringLiteral("profile %1 default route: %2 (simulated)").arg(profile, target);
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("SetProfileDefault"), true, m_commandMessage);
    return id;
}

QString FakeCoreBackend::renameProfile(const QString &from, const QString &to)
{
    if (refuseIfMutationBlocked(QStringLiteral("RenameProfile"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("RenameProfile"), false, m_lastCommandError);
        return id;
    }
    if (from == QStringLiteral("default") || !m_profiles.contains(from) || m_profiles.contains(to)) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("RenameProfile"), false,
                                  QStringLiteral("profile %1 cannot be renamed to %2").arg(from, to));
        return id;
    }
    m_profiles.replaceInStrings(from, to);
    if (m_activeProfile == from)
        m_activeProfile = to;
    if (m_profileDefaults.contains(from)) {
        const QVariant value = m_profileDefaults.take(from);
        m_profileDefaults.insert(to, value);
    }
    for (auto it = m_roleProfiles.begin(); it != m_roleProfiles.end(); ++it)
        it.value().replaceInStrings(from, to);
    m_commandMessage = QStringLiteral("profile %1 renamed to %2 (simulated)").arg(from, to);
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("RenameProfile"), true, m_commandMessage);
    return id;
}

QString FakeCoreBackend::removeProfile(const QString &name, const QString &fallback)
{
    if (refuseIfMutationBlocked(QStringLiteral("RemoveProfile"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("RemoveProfile"), false, m_lastCommandError);
        return id;
    }
    if (name == QStringLiteral("default") || !m_profiles.contains(name)) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("RemoveProfile"), false,
                                  QStringLiteral("profile %1 cannot be removed").arg(name));
        return id;
    }
    if (m_activeProfile == name) {
        if (fallback.isEmpty() || fallback == name || !m_profiles.contains(fallback)) {
            const QString id = nextRequestId();
            emitCommandFinishedQueued(id, QStringLiteral("RemoveProfile"), false,
                                      QStringLiteral("removing the active profile %1 requires an existing fallback profile").arg(name));
            return id;
        }
        // The core switches FIRST; the fake mirrors that order so the UI can
        // never observe the removed profile as active.
        m_activeProfile = fallback;
    }
    m_profiles.removeAll(name);
    m_profileDefaults.remove(name);
    m_commandMessage = QStringLiteral("profile %1 removed (simulated)").arg(name);
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("RemoveProfile"), true, m_commandMessage);
    return id;
}

QString FakeCoreBackend::disconnectDefaultRole(const QString &roleId)
{
    if (refuseIfMutationBlocked(QStringLiteral("DisconnectDefaultRole"))) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("DisconnectDefaultRole"), false, m_lastCommandError);
        return id;
    }
    const int row = m_roles.rowForId(roleId);
    if (row < 0 || m_roles.roleAt(row).id != roleId || m_bypassMode != roleId) {
        const QString id = nextRequestId();
        emitCommandFinishedQueued(id, QStringLiteral("DisconnectDefaultRole"), false,
                                  QStringLiteral("role %1 is not the current global default route").arg(roleId));
        return id;
    }
    // The composite action: the protected handover to direct, then the ordinary
    // disconnect.
    m_bypassMode = QStringLiteral("direct");
    m_profileDefaults.insert(m_activeProfile, QStringLiteral("direct"));
    auto role = m_roles.roleAt(row);
    role.state = QStringLiteral("Stopped");
    role.stateText = QStringLiteral("Stopped");
    role.leshyPublished = false;
    role = withActions(role);
    m_roles.updateRole(row, role);
    m_commandMessage = QStringLiteral("%1 disconnected; the default route is direct (simulated)").arg(roleId);
    bumpRevision();
    const QString id = nextRequestId();
    emitCommandFinishedQueued(id, QStringLiteral("DisconnectDefaultRole"), true, m_commandMessage);
    return id;
}

// Eleven deterministic fixtures. Index 0 is the healthy/stopped baseline; the
// remainder cover the recovery, underlay-loss, per-role failure and partial
// protection states the core snapshot contract exposes. Every fixture is fully
// specified (no ad-hoc QML booleans) so tests can assert on each one.
void FakeCoreBackend::applyScenario(int scenario)
{
    auto p = primaryRole();
    auto s = secondaryRole();
    p.desiredEnabled = scenario != 0;
    s.desiredEnabled = scenario != 0;
    m_underlaySummary = QStringLiteral("Wi-Fi · wlan0 · 192.168.1.52");

    switch (scenario) {
    case 1:
        p.state = p.stateText = QStringLiteral("Ready");
        p.leshyPublished = leshySupported();
        p.lastRecovery = QStringLiteral("Validated on underlay epoch 42");
        s.state = s.stateText = QStringLiteral("Recovering");
        s.parkedRoutes = 14;
        s.lastRecovery = QStringLiteral("Transport restart after underlay change");
        break;
    case 2:
        p.state = p.stateText = QStringLiteral("WaitingForUnderlay");
        p.endpointState = QStringLiteral("pending");
        p.parkedRoutes = 8;
        s.state = s.stateText = QStringLiteral("WaitingForUnderlay");
        s.endpointState = QStringLiteral("pending");
        s.parkedRoutes = 14;
        m_underlaySummary = QStringLiteral("Physical network unavailable");
        break;
    case 3:
        p.state = p.stateText = QStringLiteral("Ready");
        p.leshyPublished = leshySupported();
        s.state = s.stateText = QStringLiteral("Failed");
        s.parkedRoutes = 14;
        s.lastError = QStringLiteral("Demo: transport validation failed");
        s.lastRecovery = QStringLiteral("Full role restart exhausted");
        break;
    case 4:
        p.state = p.stateText = QStringLiteral("Ready");
        p.leshyPublished = leshySupported();
        p.lastRecovery = QStringLiteral("Validated on underlay epoch 42");
        s.state = s.stateText = QStringLiteral("Ready");
        s.leshyPublished = leshySupported();
        s.lastRecovery = QStringLiteral("Validated on underlay epoch 42");
        break;
    case 5:
        p.state = p.stateText = QStringLiteral("Recovering");
        p.parkedRoutes = 6;
        p.lastRecovery = QStringLiteral("Transport restart after underlay change");
        s.state = s.stateText = QStringLiteral("Ready");
        s.leshyPublished = leshySupported();
        break;
    case 6:
        p.state = p.stateText = QStringLiteral("Stopped");
        s.state = s.stateText = QStringLiteral("Ready");
        s.leshyPublished = leshySupported();
        s.lastRecovery = QStringLiteral("Validated on underlay epoch 42");
        break;
    case 7:
        p.state = p.stateText = QStringLiteral("Connecting");
        s.state = s.stateText = QStringLiteral("Connecting");
        break;
    case 8:
        p.state = p.stateText = QStringLiteral("Recovering");
        p.validationState = QStringLiteral("pending");
        p.parkedRoutes = 4;
        p.lastRecovery = QStringLiteral("Awaiting current-epoch validation");
        s.state = s.stateText = QStringLiteral("WaitingForUnderlay");
        s.parkedRoutes = 14;
        s.endpointState = QStringLiteral("pending");
        break;
    case 9:
        p.state = p.stateText = QStringLiteral("Failed");
        p.parkedRoutes = 20;
        p.lastError = QStringLiteral("Demo: recovery attempts exhausted");
        p.lastRecovery = QStringLiteral("Full role restart exhausted");
        s.state = s.stateText = QStringLiteral("Stopped");
        break;
    case 10:
        // The core reports PartiallyReady when some desired roles are Ready
        // and the rest are neither recovering nor waiting (toad/internal/core/
        // snapshot.go). This is the state where the connect control used to
        // offer a dead CONNECT while two thirds of the tunnels were live.
        p.state = p.stateText = QStringLiteral("Ready");
        p.leshyPublished = leshySupported();
        p.lastRecovery = QStringLiteral("Validated on underlay epoch 42");
        s.state = s.stateText = QStringLiteral("Connecting");
        s.lastError = QStringLiteral("Demo: data phase stalled");
        break;
    default:
        m_aggregateState = QStringLiteral("Stopped");
        break;
    }

    m_roles.setRoles({withActions(p), withActions(s)});
    updateAggregateState();
    bumpRevision();
}

void FakeCoreBackend::bumpRevision()
{
    ++m_revision;
    emit snapshotChanged();
}

QString FakeCoreBackend::createTunnel(const QVariantMap &spec)
{
	    if (refuseIfMutationBlocked(QStringLiteral("CreateTunnel"))) {
	        const QString id = nextRequestId();
	        emitCommandFinishedQueued(id, QStringLiteral("CreateTunnel"), false, m_lastCommandError);
	        return id;
	    }
    const QString name = spec.value(QStringLiteral("name")).toString().trimmed();
	const QString protocol = spec.value(QStringLiteral("protocol")).toString().trimmed();
	if (name.isEmpty() || protocol.isEmpty()) {
		m_commandMessage = QStringLiteral("tunnel name and protocol are required");
		bumpRevision();
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("CreateTunnel"), false, m_commandMessage);
		return id;
	}

	RoleSnapshot role;
	role.id = name;
	role.label = name;
	role.protocol = protocol;
	role.server = spec.value(QStringLiteral("endpoint")).toString();
	role.state = QStringLiteral("Stopped");
	role.stateText = QStringLiteral("Stopped");
	m_roles.addRole(role);

	const QString profile = spec.value(QStringLiteral("profile")).toString().trimmed();
	if (!profile.isEmpty() && !m_profiles.contains(profile)) m_profiles.append(profile);
	m_commandMessage = QStringLiteral("created %1 (simulated)").arg(name);
	bumpRevision();
	const QString id = nextRequestId();
	emitCommandFinishedQueued(id, QStringLiteral("CreateTunnel"), true, m_commandMessage);
	return id;
}

QString FakeCoreBackend::setBypassMode(const QString &mode)
{
	if (refuseIfMutationBlocked(QStringLiteral("SetBypassMode"))) {
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("SetBypassMode"), false, m_lastCommandError);
		return id;
	}
	m_bypassMode = mode.isEmpty() ? QStringLiteral("direct") : mode;
	m_commandMessage = QStringLiteral("bypass mode: %1 (simulated)").arg(m_bypassMode);
	bumpRevision();
	const QString id = nextRequestId();
	emitCommandFinishedQueued(id, QStringLiteral("SetBypassMode"), true, m_commandMessage);
	return id;
}

QStringList FakeCoreBackend::roleLabels() const
{
	QStringList labels;
	for (int row = 0; row < m_roles.rowCount(); ++row)
		labels.append(m_roles.roleAt(row).label);
	return labels;
}

QVariantMap FakeCoreBackend::routingLists() const
{
	// 09G-W2.3: keyed by the stable role id, like the real core's lists —
	// the display label is UI-side only.
	QVariantMap lists;
	for (int row = 0; row < m_roles.rowCount(); ++row)
		lists.insert(m_roles.roleAt(row).id, QString());
	lists.insert(QStringLiteral("bypass"), QString());
	for (auto it = m_routingLists.cbegin(); it != m_routingLists.cend(); ++it)
		lists.insert(it.key(), it.value());
	return lists;
}

QVariantList FakeCoreBackend::routingZones() const
{
	QVariantList zones;
	zones.append(QVariantMap{{QStringLiteral("name"), QStringLiteral("primary")},
	                          {QStringLiteral("mode"), QStringLiteral("inclusive")},
	                          {QStringLiteral("route_target"), QStringLiteral("/run/kikimora/leshy/vpn/awg.dev")}});
	zones.append(QVariantMap{{QStringLiteral("name"), QStringLiteral("secondary")},
	                          {QStringLiteral("mode"), QStringLiteral("inclusive")},
	                          {QStringLiteral("route_target"), QStringLiteral("/run/kikimora/leshy/vpn/xray.dev")}});
	return zones;
}

QString FakeCoreBackend::saveRoutingList(const QString &name, const QString &content)
{
	if (refuseIfMutationBlocked(QStringLiteral("SetRoutingList"))) {
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("SetRoutingList"), false, m_lastCommandError);
		return id;
	}
	QStringList kept;
	for (const QString &raw : content.split(QLatin1Char('\n'))) {
		const QString line = raw.trimmed();
		if (line.isEmpty() || line.startsWith(QLatin1Char('#'))) continue;
		kept.append(line.toLower());
	}
	const QString normalized = kept.join(QLatin1Char('\n'));
	m_commandMessage = QStringLiteral("%1 list saved (simulated)").arg(name);
	const QString id = nextRequestId();
	if (m_deferRoutingListPublish) {
		// Mirror the real wire contract: completion first, lists on resync.
		m_deferredRoutingLists.insert(name, normalized);
		emitCommandFinishedQueued(id, QStringLiteral("SetRoutingList"), true, m_commandMessage);
		return id;
	}
	m_routingLists[name] = normalized;
	bumpRevision();
	emitCommandFinishedQueued(id, QStringLiteral("SetRoutingList"), true, m_commandMessage);
	return id;
}

void FakeCoreBackend::publishDeferredRoutingLists()
{
	if (m_deferredRoutingLists.isEmpty()) return;
	for (auto it = m_deferredRoutingLists.cbegin(); it != m_deferredRoutingLists.cend(); ++it)
		m_routingLists[it.key()] = it.value().toString();
	m_deferredRoutingLists.clear();
	bumpRevision();
}

QString FakeCoreBackend::removeTunnel(const QString &name)
{
	if (refuseIfMutationBlocked(QStringLiteral("RemoveTunnel"))) {
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("RemoveTunnel"), false, m_lastCommandError);
		return id;
	}
	QVector<RoleSnapshot> kept;
	for (int row = 0; row < m_roles.rowCount(); ++row) {
		const RoleSnapshot role = m_roles.roleAt(row);
		if (role.label != name) kept.append(role);
	}
	m_roles.setRoles(kept);
	m_commandMessage = QStringLiteral("removed %1 (simulated)").arg(name);
	bumpRevision();
	const QString id = nextRequestId();
	emitCommandFinishedQueued(id, QStringLiteral("RemoveTunnel"), true, m_commandMessage);
	return id;
}

QString FakeCoreBackend::importTunnel(const QString &raw, const QString &name,
                                      const QString &profile)
{
    // 09G-W3.9: the fake is a simulator, not a protocol authority — it
    // sniffs the share scheme for the role's protocol label and builds the
    // stopped desired=false role exactly like the live core transaction
    // lands it. Field-level parsing never happens here.
    const QString trimmedName = name.trimmed();
    if (trimmedName.isEmpty()) {
        m_commandMessage = "a valid tunnel name is required";
        bumpRevision();
        return {};
    }
    const QString id = nextRequestId();
    if (refuseIfMutationBlocked(QStringLiteral("ImportTunnel"))) {
        emitCommandFinishedQueued(id, QStringLiteral("ImportTunnel"), false, m_lastCommandError);
        return id;
    }
    QString protocol = QStringLiteral("vless-reality");
    const QString lower = raw.trimmed().left(16).toLower();
    if (lower.startsWith("vpn://") || lower.startsWith("wg://")
            || lower.startsWith("wireguard://") || lower.startsWith("amneziawg://")
            || lower.startsWith("[interface]"))
        protocol = QStringLiteral("amneziawg2");
    RoleSnapshot role;
    role.id = trimmedName;
    role.label = trimmedName;
    role.protocol = protocol;
    role.state = QStringLiteral("Stopped");
    role.stateText = QStringLiteral("Stopped");
    m_roles.addRole(role);
    if (!profile.isEmpty() && profile != "default" && !m_profiles.contains(profile))
        m_profiles.append(profile);
    m_commandMessage = QStringLiteral("imported %1 (simulated)").arg(trimmedName);
    bumpRevision();
    emitCommandFinishedQueued(id, QStringLiteral("ImportTunnel"), true, m_commandMessage);
    return id;
}

QString FakeCoreBackend::createOpenConnectTunnel(const QVariantMap &form)
{
    const QString trimmedName = form.value(QStringLiteral("name")).toString().trimmed();
    if (trimmedName.isEmpty()) {
        m_commandMessage = "a valid tunnel name is required";
        bumpRevision();
        return {};
    }
    const QString id = nextRequestId();
    if (refuseIfMutationBlocked(QStringLiteral("CreateOpenConnectTunnel"))) {
        emitCommandFinishedQueued(id, QStringLiteral("CreateOpenConnectTunnel"), false, m_lastCommandError);
        return id;
    }
    RoleSnapshot role;
    role.id = trimmedName;
    role.label = trimmedName;
    role.protocol = QStringLiteral("openconnect");
    role.state = QStringLiteral("Stopped");
    role.stateText = QStringLiteral("Stopped");
    m_roles.addRole(role);
    const QString profile = form.value(QStringLiteral("profile")).toString();
    if (!profile.isEmpty() && profile != "default" && !m_profiles.contains(profile))
        m_profiles.append(profile);
    m_commandMessage = QStringLiteral("created %1 (simulated)").arg(trimmedName);
    bumpRevision();
    emitCommandFinishedQueued(id, QStringLiteral("CreateOpenConnectTunnel"), true, m_commandMessage);
    return id;
}

QString FakeCoreBackend::setRoleIpv6(const QString &roleId, bool enabled)
{
    if (refuseIfMutationBlocked(QStringLiteral("SetRoleIPv6"))) return {};
    const int row = m_roles.rowForId(roleId);
    auto role = m_roles.roleAt(row);
    if (role.id != roleId)
        return {};
    role.leshyIpv6 = enabled;
    role.ipv6Configured = enabled;
    role.ipv6Ready = enabled && role.state == QStringLiteral("Ready");
    role.ipv6Reason = (!role.ipv6Ready && role.ipv6Configured)
                          ? QStringLiteral("IPv6 route pending") : QString();
    m_roles.updateRole(row, withActions(role));
    bumpRevision();
    return roleId;
}

void FakeCoreBackend::setRoleSelectedRoutes(int row, const QVariantMap &stats)
{
    auto role = m_roles.roleAt(row);
    if (role.id.isEmpty())
        return;
    role.selectedRoutes = stats;
    m_roles.updateRole(row, withActions(role));
    bumpRevision();
}

QString FakeCoreBackend::setTunnelProfiles(const QString &name, const QStringList &profiles)
{
	if (refuseIfMutationBlocked(QStringLiteral("SetTunnelProfiles"))) {
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("SetTunnelProfiles"), false, m_lastCommandError);
		return id;
	}
	QStringList membership;
	for (const QString &profile : profiles) {
		if (!profile.trimmed().isEmpty() && !membership.contains(profile.trimmed()))
			membership.append(profile.trimmed());
	}
	if (name.trimmed().isEmpty() || membership.isEmpty()) {
		m_commandMessage = QStringLiteral("tunnel name and at least one profile are required");
		bumpRevision();
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("SetTunnelProfiles"), false, m_commandMessage);
		return id;
	}
	m_roleProfiles[name.trimmed()] = membership;
	for (const QString &profile : membership) {
		if (!m_profiles.contains(profile)) m_profiles.append(profile);
	}
	m_commandMessage = QStringLiteral("%1 moved to [%2] (simulated)")
		.arg(name.trimmed(), membership.join(QStringLiteral(", ")));
	bumpRevision();
	const QString id = nextRequestId();
	emitCommandFinishedQueued(id, QStringLiteral("SetTunnelProfiles"), true, m_commandMessage);
	return id;
}

QString FakeCoreBackend::createProfile(const QString &name, const QStringList &roles)
{
	if (refuseIfMutationBlocked(QStringLiteral("CreateProfile"))) {
		const QString id = nextRequestId();
		emitCommandFinishedQueued(id, QStringLiteral("CreateProfile"), false, m_lastCommandError);
		return id;
	}
	const QString profile = name.trimmed();
	static const QRegularExpression validName(QStringLiteral("^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$"));
	const QString requestId = nextRequestId();
	auto reject = [this, &profile, requestId](const QString &reason) {
		m_commandMessage = reason;
		m_lastCommandError = reason;
		bumpRevision();
		emitCommandFinishedQueued(requestId, QStringLiteral("CreateProfile"), false, reason);
	};
	if (profile.isEmpty()) {
		reject(QStringLiteral("profile name is required"));
		return requestId;
	}
	if (!validName.match(profile).hasMatch()) {
		reject(QStringLiteral("invalid profile name %1").arg(profile));
		return requestId;
	}
	if (m_profiles.contains(profile)) {
		reject(QStringLiteral("profile %1 already exists").arg(profile));
		return requestId;
	}
	m_profiles.append(profile);
	// The new profile contains exactly the selected roles; every other profile keeps
	// its own set, so one role can serve several profiles.
	for (int row = 0; row < m_roles.rowCount(); ++row) {
		const QString roleId = m_roles.roleAt(row).id;
		QStringList membership = m_roleProfiles.value(roleId);
		if (roles.contains(roleId)) {
			if (!membership.contains(profile))
				membership.append(profile);
		} else {
			membership.removeAll(profile);
		}
		m_roleProfiles[roleId] = membership;
	}
	m_commandMessage = QStringLiteral("profile %1 added (simulated)").arg(profile);
	m_lastCommandError.clear();
	bumpRevision();
	emitCommandFinishedQueued(requestId, QStringLiteral("CreateProfile"), true, m_commandMessage);
	return requestId;
}
