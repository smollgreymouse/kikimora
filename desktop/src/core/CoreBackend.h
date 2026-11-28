#pragma once

#include <QMetaObject>
#include <QObject>
#include <QString>
#include <QVariantMap>

#include "models/RoleListModel.h"


// UI-facing contract for the future Kikimora core connection.
//
// FakeCoreBackend implements it in this prototype. A future LocalIpcBackend should
// implement the same surface and translate versioned Go-core snapshots/events into
// these presentation properties. QML must not depend on FakeCoreBackend directly.
class CoreBackend : public QObject
{
    Q_OBJECT
    Q_PROPERTY(QString backendKind READ backendKind CONSTANT)
    Q_PROPERTY(QString platformName READ platformName CONSTANT)
    Q_PROPERTY(QString coreState READ coreState NOTIFY snapshotChanged)
    Q_PROPERTY(QString activeProfile READ activeProfile NOTIFY snapshotChanged)
    Q_PROPERTY(QStringList profiles READ profiles NOTIFY snapshotChanged)
    Q_PROPERTY(QString underlaySummary READ underlaySummary NOTIFY snapshotChanged)
    Q_PROPERTY(QVariantMap underlay READ underlay NOTIFY snapshotChanged)
    Q_PROPERTY(QString lastCommandError READ lastCommandError NOTIFY snapshotChanged)
    Q_PROPERTY(QString aggregateState READ aggregateState NOTIFY snapshotChanged)
    Q_PROPERTY(QString aggregateStateText READ aggregateStateText NOTIFY snapshotChanged)
    Q_PROPERTY(QString aggregateActionText READ aggregateActionText NOTIFY snapshotChanged)
    Q_PROPERTY(qulonglong revision READ revision NOTIFY snapshotChanged)
    Q_PROPERTY(bool leshySupported READ leshySupported NOTIFY snapshotChanged)
    Q_PROPERTY(bool simulated READ simulated NOTIFY snapshotChanged)
    Q_PROPERTY(RoleListModel* roles READ roles CONSTANT)
    Q_PROPERTY(QString lastCommandMessage READ lastCommandMessage NOTIFY snapshotChanged)
    // Typed transport problem state (09G-W1.4), exactly one of:
    // none | access-denied | server-missing | connection-refused | other.
    // An Unavailable core is a transport problem, never an API incompatibility.
    Q_PROPERTY(QString connectionProblem READ connectionProblem NOTIFY snapshotChanged)
    // Current Leshy routing lists, keyed by primary/secondary/bypass.
    Q_PROPERTY(QVariantMap routingLists READ routingLists NOTIFY snapshotChanged)
    // Leshy zones: which device each routing list is carried through.
    Q_PROPERTY(QVariantList routingZones READ routingZones NOTIFY snapshotChanged)
    // Global rule for traffic no role claims: "direct" or a role that carries it.
    // EFFECTIVE active owner only; the per-profile preference is profileDefaults.
    Q_PROPERTY(QString bypassMode READ bypassMode NOTIFY snapshotChanged)
    // 09G-W4.8: the durable per-profile default preference (profile -> direct |
    // role). The configured value a profile switch will use, distinct from the
    // effective bypassMode above.
    Q_PROPERTY(QVariantMap profileDefaults READ profileDefaults NOTIFY snapshotChanged)
    // True while one profile switch holds the core's composition: every other
    // policy mutation is rejected, so the UI disables them.
    Q_PROPERTY(bool compositionTransitionActive READ compositionTransitionActive NOTIFY snapshotChanged)
    // The two profile names of the in-flight switch, for the progress line.
    Q_PROPERTY(QString profileTransitionFrom READ profileTransitionFrom NOTIFY snapshotChanged)
    Q_PROPERTY(QString profileTransitionTo READ profileTransitionTo NOTIFY snapshotChanged)
    // Role labels as a plain list: a QML binding over a model function is evaluated once and
    // never follows later snapshots, which left the routing page without roles.
    Q_PROPERTY(QStringList roleLabels READ roleLabels NOTIFY snapshotChanged)
    // Kernel-observer health from the core snapshot (netlink, converger, sleep,
    // NetworkManager) with the last error of each.
    Q_PROPERTY(QVariantMap observers READ observers NOTIFY snapshotChanged)
    // One-shot GetDiagnosticsSnapshot payload: versions, platform, socket,
    // managed interfaces, desired-state status.
    Q_PROPERTY(QVariantMap diagnostics READ diagnostics NOTIFY snapshotChanged)
    // --- Core-reported safety truth (U1, roadmap §8). QML renders these; it
    // never reconstructs them from aggregate state. ---
    // True only after the core bound its control socket and published an
    // authoritative snapshot for this connection.
    Q_PROPERTY(bool startupReady READ startupReady NOTIFY snapshotChanged)
    Q_PROPERTY(bool managedMode READ managedMode NOTIFY snapshotChanged)
    Q_PROPERTY(qulonglong modeGeneration READ modeGeneration NOTIFY snapshotChanged)
    // Short core-provided fingerprints; full ids/tokens never reach the UI.
    Q_PROPERTY(QString activationIdFingerprint READ activationIdFingerprint NOTIFY snapshotChanged)
    // none | prepared | config_written | marker_written
    Q_PROPERTY(QString modeTransition READ modeTransition NOTIFY snapshotChanged)
    Q_PROPERTY(QString modeTransitionIdFingerprint READ modeTransitionIdFingerprint NOTIFY snapshotChanged)
    Q_PROPERTY(bool routeAuthorityReady READ routeAuthorityReady NOTIFY snapshotChanged)
    Q_PROPERTY(QString routeAuthorityError READ routeAuthorityError NOTIFY snapshotChanged)
    // Derived channel/safety policy (both backends compute the same rules):
    // commandChannelReady = apiCompatible && authoritative snapshot on this
    // connection && startupReady && modeTransition == "none".
    Q_PROPERTY(bool commandChannelReady READ commandChannelReady NOTIFY snapshotChanged)
    // Compatible Handshake v3 accepted AND still the current connection.
    Q_PROPERTY(bool apiCompatible READ apiCompatible NOTIFY snapshotChanged)
    Q_PROPERTY(QStringList coreCapabilities READ coreCapabilities NOTIFY snapshotChanged)
    // Fail-closed action gates. QML disables on these and the backend also
    // refuses the programmatic calls by class.
    Q_PROPERTY(bool safeToMutate READ safeToMutate NOTIFY snapshotChanged)
    Q_PROPERTY(bool safeToDisconnect READ safeToDisconnect NOTIFY snapshotChanged)
    Q_PROPERTY(bool diagnosticsAvailable READ diagnosticsAvailable NOTIFY snapshotChanged)
    Q_PROPERTY(bool diagnosticsMutable READ diagnosticsMutable NOTIFY snapshotChanged)

public:
    explicit CoreBackend(QObject *parent = nullptr) : QObject(parent) {}
    ~CoreBackend() override = default;

    virtual QString backendKind() const = 0;
    virtual QString platformName() const = 0;
    virtual QString coreState() const = 0;
    // The typed transport problem of the current connection (09G-W1.4). The
    // default is "none": a backend that cannot know the transport state does
    // not invent one. RealCoreClient maps CoreSocket::lastProblem().
    virtual QString connectionProblem() const { return QStringLiteral("none"); }
    virtual QString activeProfile() const = 0;
    virtual QStringList profiles() const = 0;
    virtual QString underlaySummary() const = 0;
    virtual QVariantMap underlay() const = 0;
    virtual QString lastCommandError() const = 0;
    virtual QString aggregateState() const = 0;
    virtual QString aggregateStateText() const = 0;
    virtual QString aggregateActionText() const = 0;
    virtual qulonglong revision() const = 0;
    virtual bool leshySupported() const = 0;
    // True when the UI is backed by a simulated core (FakeCore or the Windows
    // prototype path). Drives the visible SIMULATED marker so the UI never
    // implies the host is actually protected.
    virtual bool simulated() const = 0;
    virtual RoleListModel *roles() = 0;
    // What the last file-changing command did, for the create flows in the UI.
    virtual QString lastCommandMessage() const = 0;
    virtual QVariantMap routingLists() const = 0;
    virtual QVariantList routingZones() const = 0;
    virtual QString bypassMode() const = 0;
    // 09G-W4.3/W4.8: the per-profile default preference map. A backend that
    // cannot report it returns an empty map, and the UI then falls back to the
    // effective owner instead of inventing a preference.
    virtual QVariantMap profileDefaults() const { return {}; }
    virtual bool compositionTransitionActive() const { return false; }
    virtual QString profileTransitionFrom() const { return {}; }
    virtual QString profileTransitionTo() const { return {}; }
    // The configured default of one profile, resolved like the core does: an
    // explicit entry, or "direct" for a known profile without one.
    Q_INVOKABLE virtual QString profileDefault(const QString &profile) const
    {
        const QVariantMap defaults = profileDefaults();
        return defaults.contains(profile) ? defaults.value(profile).toString()
                                          : QStringLiteral("direct");
    }
    // 09G-W4.8: QML cannot bind to an invokable — a method call is evaluated
    // once and never re-evaluated on a snapshot change. This NOTIFY-backed
    // property is the binding surface; profileDefault() stays available for
    // imperative lookups and for the profile sheet.
    Q_PROPERTY(QString activeProfileDefault READ activeProfileDefault NOTIFY snapshotChanged)
    virtual QString activeProfileDefault() const
    {
        return profileDefault(activeProfile());
    }
    // The stable role ids of the active profile, so QML never has to translate
    // a display label back into an id.
    Q_PROPERTY(QStringList activeProfileRoleIds READ activeProfileRoleIds NOTIFY snapshotChanged)
    virtual QStringList activeProfileRoleIds() const { return {}; }
    // Which of those ids are connected right now: the active profile may only
    // use one of them as its default route (the core's precondition).
    Q_PROPERTY(QStringList activeProfileConnectedRoleIds READ activeProfileConnectedRoleIds NOTIFY snapshotChanged)
    virtual QStringList activeProfileConnectedRoleIds() const { return {}; }
    virtual QStringList roleLabels() const = 0;
    virtual QVariantMap observers() const = 0;
    virtual QVariantMap diagnostics() const = 0;
    // Safety truth and policy (U1). Defaults are fail-closed: a backend that
    // does not know the core's state must refuse every action.
    virtual bool startupReady() const { return false; }
    virtual bool managedMode() const { return false; }
    virtual qulonglong modeGeneration() const { return 0; }
    virtual QString activationIdFingerprint() const { return {}; }
    virtual QString modeTransition() const { return QStringLiteral("none"); }
    virtual QString modeTransitionIdFingerprint() const { return {}; }
    virtual bool routeAuthorityReady() const { return false; }
    virtual QString routeAuthorityError() const { return {}; }
    virtual bool commandChannelReady() const { return false; }
    virtual bool apiCompatible() const { return false; }
    virtual QStringList coreCapabilities() const { return {}; }
    // 09G-W3.8: one non-virtual convenience over coreCapabilities() — the
    // live import/create/remove UI gates on the core-reported semantic
    // capability strings (live-role-crud-v1, canonical-import-v1,
    // openconnect-create-v1); both backends share this lookup.
    Q_INVOKABLE bool hasCapability(const QString &capability) const
    {
        return coreCapabilities().contains(capability);
    }
    virtual bool safeToMutate() const { return false; }
    virtual bool safeToDisconnect() const { return false; }
    virtual bool diagnosticsAvailable() const { return false; }
    virtual bool diagnosticsMutable() const { return false; }
    // One explicit GetDiagnosticsSnapshot request; the settings card calls it
    // when the operator expands the diagnostics section.
    // 09G-W1.5: an immediate redial used after a successful first-run
    // authorization — the helper just re-established reachability, so the
    // exponential backoff must not delay the UI leaving Unavailable.
    Q_INVOKABLE virtual void reconnectNow() = 0;
    Q_INVOKABLE virtual void refreshDiagnostics() = 0;
    // Turn the rolling log capture on or off. The core persists the choice and
    // starts or stops collecting without a restart.
    Q_INVOKABLE virtual QString setDiagnosticsCapture(bool enabled) = 0;
    Q_INVOKABLE virtual QString setBypassMode(const QString &mode) = 0;
    // Profile membership of a role, as the backend knows it. The fake keeps it in memory,
    // the real client cannot read it back without parsing configurations, so it answers
    // with the last membership it was told about.
    Q_INVOKABLE virtual QStringList profilesForRole(const QString &name) const = 0;

    // 09G-W2.3: every user-visible mutation returns a request id and reports
    // exactly one commandFinished for it. Read-only refreshes stay void.
    Q_INVOKABLE virtual QString toggleAll() = 0;
    Q_INVOKABLE virtual QString connectAll() = 0;
    Q_INVOKABLE virtual QString disconnectAll() = 0;
    // 09G-W2.2: every role mutation addresses the role by its stable id
    // (RoleSnapshot::id), never a model row. The return value is the
    // request id for the operation-local completion (W2.3).
    Q_INVOKABLE virtual QString roleAction(const QString &roleId) = 0;
    // Per-role action selected from the core-reported available_actions list.
    Q_INVOKABLE virtual QString roleActionByName(const QString &roleId,
                                                 const QString &action) = 0;
    Q_INVOKABLE virtual QString retryRole(const QString &roleId) = 0;
    Q_INVOKABLE virtual QString validateRole(const QString &roleId) = 0;
    Q_INVOKABLE virtual QString rediscoverEndpoints(const QString &roleId) = 0;
    // Per-role IPv6 (AAAA) policy for the generated Leshy zones: the UI
    // toggle calls this, the core persists the choice and regenerates.
    Q_INVOKABLE virtual QString setRoleIpv6(const QString &roleId, bool enabled) = 0;
    Q_INVOKABLE virtual void nextDemoScenario() = 0;
    Q_INVOKABLE virtual QString setActiveProfile(const QString &name) = 0;
    // 09G-W4.8: the per-profile default preference and the complete profile
    // lifecycle. Every call returns a W2 request id and reports one
    // commandFinished for it.
    Q_INVOKABLE virtual QString setProfileDefault(const QString &profile, const QString &mode) = 0;
    Q_INVOKABLE virtual QString renameProfile(const QString &from, const QString &to) = 0;
    // Removing the ACTIVE profile needs a fallback: the core switches first,
    // so a crash never leaves it active on a deleted profile.
    Q_INVOKABLE virtual QString removeProfile(const QString &name, const QString &fallback) = 0;
    // 09G-W4.7: the compose action advertised for the effective default owner
    // ("disconnect-and-direct"), which the bare disconnect must not accept.
    Q_INVOKABLE virtual QString disconnectDefaultRole(const QString &roleId) = 0;
    // 09G-W5.9: the transactional role edit. The patch carries only the fields
    // the operator changed; the core validates it and either proves the new
    // configuration on a replacement process or restores the exact old one.
    Q_INVOKABLE virtual QString updateRole(const QVariantMap &patch) = 0;
    // The technical id of the role whose configuration is being applied right
    // now (09G-W5.7); empty means no edit is in flight.
    Q_PROPERTY(QString roleConfigUpdate READ roleConfigUpdate NOTIFY snapshotChanged)
    virtual QString roleConfigUpdate() const { return {}; }
    // Write a new tunnel through the core: 09G-W3 the create is live —
    // the role appears in the next authoritative snapshot, stopped and
    // desired=false, with no core restart.
    Q_INVOKABLE virtual QString createTunnel(const QVariantMap &spec) = 0;
    // A profile is an explicit set of roles: a new one starts empty unless roles are
    // passed here. A role may be named by several profiles.
    Q_INVOKABLE virtual QString createProfile(const QString &name, const QStringList &roles) = 0;
    // Replace the profile membership of a tunnel: the move path between profiles.
    Q_INVOKABLE virtual QString setTunnelProfiles(const QString &name, const QStringList &profiles) = 0;
    // 09G-W3.9: the desktop is never a protocol authority. The import sends
    // the raw share text plus the operator-owned name and target profile to
    // the core, which is the only parser; the answer is one request id. The
    // clipboard lives on DesktopIntegration: the core backend contract is
    // linked by targets that carry QtCore only.
    Q_INVOKABLE virtual QString importTunnel(const QString &raw,
                                             const QString &name,
                                             const QString &profile) = 0;
    // 09G-W3.9: the structured OpenConnect create wizard. The form carries
    // name/profile/gateway/username/auth_group/auth_method/secret; the core
    // writes the secret into its own store.
    Q_INVOKABLE virtual QString createOpenConnectTunnel(const QVariantMap &form) = 0;
    // Delete a tunnel configuration the core wrote: 09G-W3 the removal is
    // live — the role leaves the composition immediately.
    Q_INVOKABLE virtual QString removeTunnel(const QString &name) = 0;
    Q_INVOKABLE virtual void refreshRoutingLists() = 0;
    Q_INVOKABLE virtual QString saveRoutingList(const QString &name, const QString &content) = 0;
    // A role feeds one Leshy list; the core writes it into the role configuration.

signals:
    void snapshotChanged();
    // 09G-W2.3: the request-scoped completion of every user-visible mutation.
    // Emitted exactly once per request id, AFTER the same frame's snapshot
    // (when it carries one) has been applied, so a form that receives a
    // successful completion can already resolve the authoritative state from
    // Core. method is the operation name; fieldErrors carries per-field
    // validation failures when the core provides them.
    void commandFinished(const QString &requestId,
                         const QString &method,
                         bool ok,
                         const QString &message,
                         const QVariantMap &fieldErrors);

protected:
    // Local completions (blocked mutations, fake-core state flips, client-side
    // validation failures) must be queued: QML stores the returned request id
    // BEFORE the completion for that id may fire, otherwise the
    // operation-local handler would miss it.
    void emitCommandFinishedQueued(const QString &id,
                                   const QString &method,
                                   bool ok,
                                   const QString &message,
                                   const QVariantMap &fieldErrors = {})
    {
        QMetaObject::invokeMethod(this, [this, id, method, ok, message, fieldErrors] {
            emit commandFinished(id, method, ok, message, fieldErrors);
        }, Qt::QueuedConnection);
    }
};
