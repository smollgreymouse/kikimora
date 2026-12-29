#pragma once

#include "core/CoreBackend.h"
#include "models/RoleListModel.h"

// Schema/state simulator for the QML layer. It publishes exactly the shapes
// the real core snapshot uses (U2), including the fail-closed safety policy,
// so a QML page cannot tell the backends apart by their contract. It is a
// test/demo device, not a Windows product fallback.
class FakeCoreBackend final : public CoreBackend
{
    Q_OBJECT

public:
    explicit FakeCoreBackend(QObject *parent = nullptr);

    QString backendKind() const override { return QStringLiteral("fake"); }
    QString platformName() const override;
    QString coreState() const override { return m_coreState; }
    QString activeProfile() const override { return m_activeProfile; }
    QStringList profiles() const override { return m_profiles; }
    QString underlaySummary() const override { return m_underlaySummary; }
    QVariantMap underlay() const override;
    QString lastCommandError() const override { return m_lastCommandError; }
    QString lastCommandMessage() const override { return m_commandMessage; }
    QString aggregateState() const override { return m_aggregateState; }
    QString aggregateStateText() const override;
    QString aggregateActionText() const override;
    qulonglong revision() const override { return m_revision; }
    bool leshySupported() const override;
    bool simulated() const override { return true; }
    RoleListModel *roles() override { return &m_roles; }

    static constexpr int fixtureCount = 11;

    QString toggleAll() override;
    QString connectAll() override;
    QString disconnectAll() override;
    QString roleAction(const QString &roleId) override;
    // 09G-W2.3: the fake's request ids are monotonically increasing.
    QString nextRequestId();
    QString roleActionByName(const QString &roleId, const QString &action) override;
    QString retryRole(const QString &roleId) override { return roleAction(roleId); }
    QString validateRole(const QString &roleId) override { return roleAction(roleId); }
    QString rediscoverEndpoints(const QString &roleId) override
    {
        // The fake has no endpoint discovery: the action lands as a state
        // flip through roleActionByName like the real core's reply would.
        return roleActionByName(roleId, QStringLiteral("rediscover"));
    }
    QString setRoleIpv6(const QString &roleId, bool enabled) override;
    void nextDemoScenario() override;
    QString setActiveProfile(const QString &name) override;
    // 09G-W4.8: the fake implements the same profile lifecycle the core does, so
    // the UI tests exercise the real semantics (an inactive profile accepts a
    // disconnected role as its future default; the active one needs it enabled).
    QString setProfileDefault(const QString &profile, const QString &mode) override;
    QString renameProfile(const QString &from, const QString &to) override;
    QString removeProfile(const QString &name, const QString &fallback) override;
    QString disconnectDefaultRole(const QString &roleId) override;
    QString updateRole(const QVariantMap &patch) override;
    QString roleConfigUpdate() const override { return m_roleConfigUpdate; }
    QString createTunnel(const QVariantMap &spec) override;
    QString createProfile(const QString &name, const QStringList &roles) override;
    QString setTunnelProfiles(const QString &name, const QStringList &profiles) override;
    QString importTunnel(const QString &raw, const QString &name,
                         const QString &profile) override;
    QString createOpenConnectTunnel(const QVariantMap &form) override;
    QString removeTunnel(const QString &name) override;
    QVariantMap routingLists() const override;
    QVariantList routingZones() const override;
    QString bypassMode() const override { return m_bypassMode; }
    QVariantMap profileDefaults() const override { return m_profileDefaults; }
    QStringList activeProfileRoleIds() const override;
    QStringList activeProfileConnectedRoleIds() const override;
    bool compositionTransitionActive() const override { return m_transitionActive; }
    QString profileTransitionFrom() const override { return m_transitionFrom; }
    QString profileTransitionTo() const override { return m_transitionTo; }
    QStringList roleLabels() const override;
    QVariantMap observers() const override;
    QVariantMap diagnostics() const override;
    void refreshDiagnostics() override { bumpRevision(); }
    // 09G-W1.5: the fake has no transport to redial.
    void reconnectNow() override {}
    QString setDiagnosticsCapture(bool enabled) override;
    bool m_captureEnabled = false;
    int m_requestCounter = 0;
    QString setBypassMode(const QString &mode) override;
    void refreshRoutingLists() override { bumpRevision(); }
    QString saveRoutingList(const QString &name, const QString &content) override;
    QStringList profilesForRole(const QString &name) const override { return m_roleProfiles.value(name); }

    // --- Safety truth and policy, same rules as RealCoreClient (U1/U2) ---
    bool startupReady() const override { return m_startupReady; }
    bool managedMode() const override { return m_managedMode; }
    qulonglong modeGeneration() const override { return m_modeGeneration; }
    QString activationIdFingerprint() const override { return m_activationIdFingerprint; }
    QString modeTransition() const override { return m_modeTransition; }
    QString modeTransitionIdFingerprint() const override { return m_modeTransitionIdFingerprint; }
    bool routeAuthorityReady() const override { return m_routeAuthorityReady; }
    QString routeAuthorityError() const override { return m_routeAuthorityError; }
    bool commandChannelReady() const override;
    bool apiCompatible() const override { return m_apiCompatible; }
    QStringList coreCapabilities() const override
    {
        if (!m_capabilitiesAvailable) return {};
        // The fake advertises the same semantics the real core does, so a UI
        // capability gate can be tested against BOTH backends (09G-W0.3).
        return {QStringLiteral("Subscribe"),
                QStringLiteral("live-role-crud-v1"),
                QStringLiteral("canonical-import-v1"),
                QStringLiteral("openconnect-create-v1"),
                QStringLiteral("profile-defaults-v1"),
                QStringLiteral("profile-crud-v1"),
                QStringLiteral("role-edit-v1")};
    }
    bool safeToMutate() const override;
    bool safeToDisconnect() const override { return commandChannelReady(); }
    bool diagnosticsAvailable() const override { return m_apiCompatible; }
    bool diagnosticsMutable() const override;

    // Scenario controls for the QML test layer: the fake is the only place
    // where safety states can be produced deterministically without a
    // privileged managed core.
    void setCoreState(const QString &state) { m_coreState = state; bumpRevision(); }
    void setCapabilitiesAvailable(bool available) { m_capabilitiesAvailable = available; bumpRevision(); }
    // Test seam for the typed transport problem state (09G-W1.4): the UI
    // renders each problem value exactly once, driven like the real
    // client maps CoreSocket::lastProblem().
    void setConnectionProblem(const QString &problem) { m_connectionProblem = problem; bumpRevision(); }
    QString connectionProblem() const override { return m_connectionProblem; }
    void setApiCompatible(bool compatible);
    void setStartupReady(bool ready);
    void setManagedAuthority(bool managed, bool authorityReady);
    void setModeTransition(const QString &phase, const QString &fingerprint = {});
    void setRouteAuthorityError(const QString &error);
    // Selected-route counters for one role, as the managed core publishes them.
    void setRoleSelectedRoutes(int row, const QVariantMap &stats);
    // The real SetRoutingList reply carries a message only; the stored lists
    // arrive in the following GetRoutingLists resync. Deferring publication
    // reproduces that ordering deterministically for the drawer regression.
    void setDeferRoutingListPublish(bool defer) { m_deferRoutingListPublish = defer; }
    void publishDeferredRoutingLists();

private:
    void applyScenario(int scenario);
    void finishConnectAll();
    void finishDisconnectAll();
    void bumpRevision();
    void updateAggregateState();
    // Same class-based refusal as RealCoreClient: a blocked mutation sets a
    // command-scoped reason and changes nothing.
    bool refuseIfMutationBlocked(const QString &method);
    bool refuseIfDisconnectBlocked(const QString &method);

    RoleListModel m_roles;
    QString m_coreState = QStringLiteral("Ready");
    QString m_activeProfile = QStringLiteral("default");
    // The real core always lists "default" first in the snapshot profiles; the
    // fake mirrors that contract so the switcher popup matches production.
    QStringList m_profiles = {QStringLiteral("default"), QStringLiteral("home"), QStringLiteral("work")};
    QString m_underlaySummary = QStringLiteral("Wi-Fi · wlan0 · 192.168.1.52");
    QString m_commandMessage;
    QString m_connectionProblem = QStringLiteral("none");
    QString m_lastCommandError;
    QHash<QString, QStringList> m_roleProfiles;
    QString m_bypassMode = QStringLiteral("direct");
    // 09G-W4.7: publish the composite owner action on the effective default
    // owner after every scenario/state change.
    void syncDefaultOwnerActions();
    // 09G-W5.3: the configured projection every fake role publishes.
    void fillConfiguredProjection(RoleSnapshot &role) const;
    // 09G-W4.8: profile -> direct | role. The fake seeds the visible profiles so
    // a default-route row always has a configured value to render.
    QVariantMap m_profileDefaults;
    bool m_transitionActive = false;
    // 09G-W5.9: the role whose configuration is being applied.
    QString m_roleConfigUpdate;
    QString m_transitionFrom;
    QString m_transitionTo;
    QVariantMap m_routingLists{{QStringLiteral("primary"), QString()},
                               {QStringLiteral("secondary"), QString()},
                               {QStringLiteral("bypass"), QString()}};
    bool m_deferRoutingListPublish = false;
    QVariantMap m_deferredRoutingLists;
    QString m_aggregateState = QStringLiteral("Stopped");
    qulonglong m_revision = 1;
    int m_scenario = 0;
    // Safety truth mirrored from the real snapshot contract; the defaults
    // describe a healthy local-mode core that just answered.
    bool m_apiCompatible = true;
    bool m_capabilitiesAvailable = true;
    bool m_authoritativeSnapshot = true;
    bool m_startupReady = true;
    bool m_managedMode = false;
    bool m_routeAuthorityReady = false;
    qulonglong m_modeGeneration = 0;
    QString m_activationIdFingerprint;
    QString m_modeTransition = QStringLiteral("none");
    QString m_modeTransitionIdFingerprint;
    QString m_routeAuthorityError;
};
