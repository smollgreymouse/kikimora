#pragma once

#include "core/CoreBackend.h"

#include <QByteArray>
#include <QJsonObject>
#include "core/CoreSocket.h"

class RealCoreClient final : public CoreBackend
{
    Q_OBJECT

public:
    explicit RealCoreClient(QObject *parent = nullptr);
    RealCoreClient(const QString &socketPath, QObject *parent);
    ~RealCoreClient() override;

    static QString defaultSocketPath();
    static bool isSocketAvailable(const QString &socketPath, int timeoutMs = 100);

    QString backendKind() const override;
    QString platformName() const override;
    QString coreState() const override;
    // Typed transport problem state (09G-W1.4).
    QString connectionProblem() const override;
    QString activeProfile() const override;
    QStringList profiles() const override;
    QString underlaySummary() const override;
    QVariantMap underlay() const override;
    QString lastCommandError() const override;
    QString lastCommandMessage() const override;
    QString aggregateState() const override;
    QString aggregateStateText() const override;
    QString aggregateActionText() const override;
    qulonglong revision() const override;
    bool leshySupported() const override;
    bool simulated() const override { return false; }
    RoleListModel *roles() override;

    QString toggleAll() override;
    QString connectAll() override;
    QString disconnectAll() override;
    QString roleAction(const QString &roleId) override;
    QString roleActionByName(const QString &roleId, const QString &action) override;
    QString retryRole(const QString &roleId) override;
    QString validateRole(const QString &roleId) override;
    QString rediscoverEndpoints(const QString &roleId) override;
    QString setRoleIpv6(const QString &roleId, bool enabled) override;
    void nextDemoScenario() override;
    QString setActiveProfile(const QString &name) override;
    // 09G-W4.8: the complete profile lifecycle and the per-profile default.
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
    QStringList profilesForRole(const QString &name) const override;
    QVariantMap routingLists() const override;
    QVariantList routingZones() const override;
    QString bypassMode() const override;
    QVariantMap profileDefaults() const override { return m_profileDefaults; }
    QStringList activeProfileRoleIds() const override { return m_activeProfileRoleIds; }
    QStringList activeProfileConnectedRoleIds() const override { return m_activeProfileConnectedRoleIds; }
    bool compositionTransitionActive() const override { return m_compositionTransitionActive; }
    QString profileTransitionFrom() const override { return m_compositionTransitionFrom; }
    QString profileTransitionTo() const override { return m_compositionTransitionTo; }
    QStringList roleLabels() const override;
    QString setBypassMode(const QString &mode) override;
    void refreshRoutingLists() override;
    QString saveRoutingList(const QString &name, const QString &content) override;
    QVariantMap observers() const override { return m_observers; }
    QVariantMap diagnostics() const override { return m_diagnostics; }
    void refreshDiagnostics() override;
    QString setDiagnosticsCapture(bool enabled) override;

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
    QStringList coreCapabilities() const override { return m_capabilities; }
    bool safeToMutate() const override;
    bool safeToDisconnect() const override { return commandChannelReady(); }
    bool diagnosticsAvailable() const override { return m_apiCompatible; }
    bool diagnosticsMutable() const override;

private:
    enum class CommandClass { Channel, Mutate, Disconnect, DiagnosticsRead, DiagnosticsMutate };

    // The safety class of every control method (roadmap §8.1). Unlisted
    // methods are handshake/lifecycle traffic and only need a live socket.
    static CommandClass commandClass(const QString &method);
    bool commandAllowed(CommandClass cls) const;
    // The class-derived blocked reason, without touching any state.
    static QString blockedReason(bool apiCompatible, bool authoritative,
                                 bool startupReady, const QString &modeTransition,
                                 bool managed, bool routeAuthorityReady);
    // Set the command-scoped blocked reason without sending any IPC frame.
    void reportBlocked(const QString &method);
    void connectToCore();
    void sendHandshake();
    void sendGetSnapshot(const QString &id = QStringLiteral("getsnapshot"));
    void sendSubscribe();
    // 09G-W2.3: the request-scoped mutation path. sendMutation is ONLY for
    // Mutate/Disconnect/DiagnosticsMutate: it allocates a fresh request id,
    // registers the pending completion and sends the frame; a blocked class
    // completes locally without any frame. sendReadRequest applies the read
    // gate and never registers a pending completion. Handshake/subscribe and
    // other channel frames keep their explicit ids and go through
    // sendRequestFrame/sendMessage directly.
    QString sendMutation(const QString &method, const QJsonObject &params = {});
    QString blockedMutation(const QString &method, const QString &reason);
    void sendReadRequest(const QString &method, const QJsonObject &params = {},
                         const QString &id = {});
    void sendRequestFrame(const QString &method, const QJsonObject &params,
                          const QString &id);
    void sendMessage(const QJsonObject &message);
    void processIncomingMessage();
    void handleSnapshot(const QJsonObject &snapshot, bool streamed, const QString &requestId);
    void updateModelFromSnapshot(const QJsonObject &snapshot);
    void setDisconnected();
    void scheduleReconnect();
public:
    void reconnectNow() override;

    // 09G-W2.3: one pending entry per in-flight user-visible mutation; the
    // matching response frame is the completion authority.
    struct PendingCommand
    {
        QString method;
    };
    QHash<QString, PendingCommand> m_pendingCommands;

    CoreSocket *socket;
    RoleListModel m_roles;
    QString m_socketPath;
    QString m_platformName;
    QString m_coreState = QStringLiteral("Disconnected");
    QString m_activeProfile;
    QStringList m_profiles;
    QString m_underlaySummary;
    QVariantMap m_underlay;
    QString m_lastCommandError;
    // Typed transport problem of the current connection (09G-W1.4):
    // none | access-denied | server-missing | connection-refused | other.
    QString m_connectionProblem = QStringLiteral("none");
    QString m_commandMessage;
    // Name of the profile a CreateProfile request is for: the reply is matched by
    // the request id and reported through commandFinished.
    QString m_roleSignature;
    QVariantMap m_routingLists;
    QVariantList m_routingZones;
    QString m_bypassMode = QStringLiteral("direct");
    // 09G-W4.8: the durable per-profile preference and the non-secret view of
    // an in-flight profile switch.
    QVariantMap m_profileDefaults;
    // 09G-W4.8: the active profile's roles, resolved from the latest snapshot.
    QStringList m_activeProfileRoleIds;
    QStringList m_activeProfileConnectedRoleIds;
    bool m_compositionTransitionActive = false;
    QString m_compositionTransitionKind;
    QString m_compositionTransitionFrom;
    QString m_compositionTransitionTo;
    // 09G-W5.9: the role whose configuration is being applied.
    QString m_roleConfigUpdate;
    QStringList m_roleLabels;
    QVariantMap m_observers;
    QVariantMap m_diagnostics;
    // Set by saveRoutingList: the reply carries a message, the lists themselves come back
    // from a following GetRoutingLists.
    bool m_resyncRoutingLists = false;
    QHash<QString, QStringList> m_roleProfiles;
    QString m_aggregateState = QStringLiteral("Stopped");
    qulonglong m_revision = 0;
    bool m_leshySupported = false;
    bool m_resyncPending = false;
    int m_reconnectAttempt = 0;
    QByteArray m_buffer;
    // --- Safety truth mapped from the current core snapshot (U1) ---
    bool m_startupReady = false;
    bool m_managedMode = false;
    qulonglong m_modeGeneration = 0;
    QString m_activationIdFingerprint;
    QString m_modeTransition = QStringLiteral("none");
    QString m_modeTransitionIdFingerprint;
    bool m_routeAuthorityReady = false;
    QString m_routeAuthorityError;
    // apiCompatible means: this connection completed a compatible Handshake.
    // It never survives a disconnect.
    bool m_apiCompatible = false;
    QStringList m_capabilities;
    // True once an authoritative snapshot was received on the current
    // connection after the handshake.
    bool m_authoritativeSnapshot = false;
};
