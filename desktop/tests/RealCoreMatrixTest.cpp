// Live-core matrix: every control the window exposes must drive the core and
// reflect it back. Kept separate from RealCoreUiTest so each case can be read on
// its own and the fixture stays tiny.
#include "DesktopIntegration.h"
#include "support/UiTestFixture.h"
#include "support/LiveCoreFixture.h"
#include "support/QmlWarningGuard.h"
#include "core/RealCoreClient.h"
#include "models/RoleListModel.h"

#include <QAction>
#include <QApplication>
#include <QElapsedTimer>
#include <QJsonDocument>
#include <QJsonObject>
#include <QDateTime>
#include <QRegularExpression>
#include <QFile>
#include <QDir>
#include <QFileInfo>
#include <QQuickItem>
#include <QQuickWindow>
#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QSignalSpy>
#include <QTest>

#include <memory>

namespace {

QQuickItem *itemByName(QObject *root, const char *name)
{
    return root ? root->findChild<QQuickItem *>(QString::fromLatin1(name)) : nullptr;
}

QQuickItem *visualItemByName(QQuickItem *root, const char *name)
{
    if (!root) return nullptr;
    if (root->objectName() == QString::fromLatin1(name)) return root;
    for (QQuickItem *child : root->childItems())
        if (auto *match = visualItemByName(child, name)) return match;
    return nullptr;
}

QList<QQuickItem *> visualItemsByName(QQuickItem *root, const char *name)
{
    QList<QQuickItem *> matches;
    if (!root) return matches;
    if (root->objectName() == QString::fromLatin1(name)) matches.append(root);
    for (QQuickItem *child : root->childItems()) matches.append(visualItemsByName(child, name));
    return matches;
}

void collectTexts(QQuickItem *root, QStringList *out)
{
    if (!root) return;
    const QVariant text = root->property("text");
    if (text.isValid() && !text.toString().isEmpty()) *out << text.toString();
    for (QQuickItem *child : root->childItems()) collectTexts(child, out);
}

QPoint clickPoint(QQuickItem *item, QQuickWindow *window)
{
    return item->mapToItem(window->contentItem(), QPointF(item->width() / 2.0, item->height() / 2.0))
        .toPoint();
}

/// The hermetic Layer-C fixture every matrix case owns (U5): missing binaries
/// are a harness failure, never a skip.
bool startOwnedCore(std::unique_ptr<UiTest::LiveCoreFixture> &fixture, QString *error, QString *socketPath)
{
    QString coreBinary, toadBinary;
    if (!UiTest::LiveCoreFixture::resolveBinaries(&coreBinary, &toadBinary, error))
        return false;
    fixture = std::make_unique<UiTest::LiveCoreFixture>(coreBinary, toadBinary);
    if (!fixture->start(error))
        return false;
    *socketPath = fixture->socketPath();
    return true;
}

bool waitForCommand(QSignalSpy &finished, const QString &request, QString *error)
{
    if (request.isEmpty()) {
        *error = QStringLiteral("empty command request");
        return false;
    }
    const auto completion = [&]() -> const QList<QVariant> * {
        for (const QList<QVariant> &row : finished)
            if (row.at(0).toString() == request) return &row;
        return nullptr;
    };
    if (!QTest::qWaitFor([&] { return completion() != nullptr; }, 20000)) {
        *error = QStringLiteral("command did not complete: %1").arg(request);
        return false;
    }
    const QList<QVariant> *row = completion();
    *error = row->at(3).toString();
    return row->at(2).toBool();
}

QObject *objectByName(QObject *root, const char *name)
{
    return root ? root->findChild<QObject *>(QString::fromLatin1(name)) : nullptr;
}

/// Wait until the item is laid out and its click point lands inside the window.
QPoint settledClickPoint(QQuickItem *item, QQuickWindow *window)
{
    const auto laidOut = [&]() -> bool {
        if (!item || item->width() <= 0.0 || item->height() <= 0.0) return false;
        const QPoint p = clickPoint(item, window);
        return p.x() >= 0 && p.y() >= 0 && p.x() < window->width() && p.y() < window->height();
    };
    (void)QTest::qWaitFor(laidOut, 2000);
    return clickPoint(item, window);
}

} // namespace

class RealCoreMatrixTest final : public QObject
{
    Q_OBJECT

private slots:
    void initTestCase()
    {
        UiTest::QmlWarningGuard::instance().install();
    }

    void init()
    {
        UiTest::QmlWarningGuard::instance().reset();
    }

    void cleanup()
    {
        const QStringList unexpected = UiTest::QmlWarningGuard::instance().unexpectedMessages();
        QVERIFY2(unexpected.isEmpty(),
                 qPrintable(QStringLiteral("unexpected QML warnings:\n%1")
                                .arg(unexpected.join(QStringLiteral("\n")))));
    }

    void roleActionDrivesTheCore();
    void settingsShowLiveState();
    void profileSwitchDrivesTheCore();
    void rapidProfileSwitchKeepsNewestIntent();
    // 09G-W4.4: the switch is now one atomic operation, so the row asserts the
    // committed pair instead of the old rejection. The name is kept so the CTest
    // history stays comparable.
    void incompatibleProfileIsRejectedAndResynced();
    void mutationMatrixDrivesTheCore();
    void createTunnelIsLive();
    void routingListsRoundTrip();
    void setRoleIpv6RoundTrip();
    void setBypassModeRoundTrip();
    void bypassOwnerMembershipRejectionResyncs();
    void diagnosticsCaptureRoundTrip();
};

void RealCoreMatrixTest::roleActionDrivesTheCore()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    UiTest::UiTestFixture<RealCoreClient> fixture(socketPath);
    QVERIFY2(fixture.root, "Main.qml did not load");
    RealCoreClient &core = fixture.core;
    QObject *rootObject = fixture.root;
    QQuickWindow *window = fixture.window;
    QVERIFY(window);

    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() >= 1, 10000);

    // The role list lives on the default screen; switching tabs and clicking a row
    // that is not visible makes the offscreen platform drop the event.
    QQuickItem *row = nullptr;
    QTRY_VERIFY_WITH_TIMEOUT((row = visualItemByName(window->contentItem(), "roleRow")) != nullptr &&
                                 row->isVisible(),
                             15000);

    const RoleSnapshot before = core.roles()->roleAt(0);

    // The per-role action lives in the drawer: open the first row, then act.
    QVERIFY2(row, "no roleRow to open");
    auto *drawer = objectByName(rootObject, "roleDrawer");
    QVERIFY2(drawer, "no roleDrawer");
    // The row sits inside a Flickable, so hit a few points in case an overlay
    // swallows the first one; the drawer reports whether the click landed.
    const auto rowPoint = settledClickPoint(row, window);
    const int offsets[] = {0, -30, 30, -60};
    bool opened = false;
    for (int dx : offsets) {
        const QPoint point = rowPoint + QPoint(dx, 0);
        QTest::mouseClick(window, Qt::LeftButton, Qt::NoModifier, point);
        if (QTest::qWaitFor([&] { return drawer->property("opened").toBool(); }, 1500)) {
            opened = true;
            break;
        }
    }
    QVERIFY2(opened, "the role row must open the drawer under the offscreen platform with the owned fixture");

    auto *button = qobject_cast<QQuickItem *>(objectByName(rootObject, "roleActionButton"));
    QVERIFY2(button, "no roleActionButton in the drawer");
    QTest::mouseClick(window, Qt::LeftButton, Qt::NoModifier, settledClickPoint(button, window));

    // The click must reach the core: the desired flag or the state changes.
    const bool actionReachedCore = QTest::qWaitFor([&] {
        return (core.roles()->roleAt(0).desiredEnabled != before.desiredEnabled) ||
               (core.roles()->roleAt(0).state != before.state);
    }, 30000);
    if (!actionReachedCore) {
        const RoleSnapshot current = core.roles()->roleAt(0);
        QFAIL(qPrintable(QStringLiteral("role action did not reach the core: buttonEnabled=%1 safeToMutate=%2 safeToDisconnect=%3 startupReady=%4 managedMode=%5 routeAuthorityReady=%6 availableActions=%7 lastCommandError=%8 state=%9 desired=%10")
                            .arg(button->isEnabled())
                            .arg(core.safeToMutate())
                            .arg(core.safeToDisconnect())
                            .arg(core.startupReady())
                            .arg(core.managedMode())
                            .arg(core.routeAuthorityReady())
                            .arg(current.availableActions.join(QLatin1Char(',')), core.lastCommandError(), current.state)
                            .arg(current.desiredEnabled)));
    }

    // And the window must render the state the core now reports.
    const RoleSnapshot after = core.roles()->roleAt(0);
    QStringList texts;
    collectTexts(window->contentItem(), &texts);
    if (!after.stateText.isEmpty()) {
        bool shown = false;
        for (const QString &text : texts)
            if (text.contains(after.stateText, Qt::CaseInsensitive)) { shown = true; break; }
        QVERIFY2(shown, qPrintable(QStringLiteral("window does not show '%1' after the click: %2")
                                       .arg(after.stateText, texts.join(QStringLiteral(" | ")))));
    }

    // Restore through the core: cleanup must not depend on the drawer staying open
    // after the action it just triggered.
    core.roleActionByName(QStringLiteral("alpha"),
                          before.desiredEnabled ? QStringLiteral("connect")
                                                : QStringLiteral("disconnect"));
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->roleAt(0).desiredEnabled == before.desiredEnabled, 60000);
}

void RealCoreMatrixTest::settingsShowLiveState()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    UiTest::UiTestFixture<RealCoreClient> fixture(socketPath);
    QVERIFY2(fixture.root, "Main.qml did not load");
    RealCoreClient &core = fixture.core;
    QObject *rootObject = fixture.root;
    QQuickWindow *window = fixture.window;
    QVERIFY(window);
    // coreState turns non-empty as soon as the socket connects; the snapshot fields
    // arrive with the first GetSnapshot/Subscribe answer, so wait for those.
    QTRY_VERIFY_WITH_TIMEOUT(!core.activeProfile().isEmpty(), 20000);
    QTRY_VERIFY_WITH_TIMEOUT(!core.underlaySummary().isEmpty(), 20000);

    const auto tabs = visualItemsByName(window->contentItem(), "bottomTabButton");
    // The current product is intentionally two pages: Home and Settings.
    QCOMPARE(tabs.size(), 2);
    auto *settingsTab = qobject_cast<QQuickItem *>(tabs.at(1));
    QVERIFY(settingsTab);
    QTest::mouseClick(window, Qt::LeftButton, Qt::NoModifier, clickPoint(settingsTab, window));
    QTRY_COMPARE_WITH_TIMEOUT(rootObject->property("selectedTab").toInt(), 1, 2000);

    auto *card = itemByName(rootObject, "settingsDiagnostics");
    QVERIFY(card);

    // The card must carry the live facts, not placeholders.
    QStringList texts;
    const auto rows = card->findChildren<QQuickItem *>();
    for (QQuickItem *row : rows)
        for (const QString &key : {QStringLiteral("label"), QStringLiteral("value")}) {
            const QVariant v = row->property(key.toUtf8().constData());
            if (v.isValid() && !v.toString().isEmpty()) texts << v.toString();
        }
    const QString joined = texts.join(QStringLiteral(" | "));
    QVERIFY2(texts.contains(core.activeProfile()), qPrintable("active profile missing: " + joined));
    QVERIFY2(texts.contains(core.underlaySummary()), qPrintable("underlay missing: " + joined));
    QVERIFY2(texts.contains(core.coreState()), qPrintable("core state missing: " + joined));
}

void RealCoreMatrixTest::profileSwitchDrivesTheCore()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    UiTest::UiTestFixture<RealCoreClient> fixture(socketPath);
    QVERIFY2(fixture.root, "Main.qml did not load");
    RealCoreClient &core = fixture.core;
    QObject *rootObject = fixture.root;
    QQuickWindow *window = fixture.window;
    QVERIFY(window);
    // The alpha/beta fixture always carries default/home/work.
    QTRY_VERIFY_WITH_TIMEOUT(core.profiles().size() >= 3, 20000);

    const QString original = core.activeProfile();
    const QStringList profiles = core.profiles();
    QString target;
    for (const QString &profile : profiles)
        if (profile != original) { target = profile; break; }
    QVERIFY(!target.isEmpty());

    auto *combo = itemByName(rootObject, "profileCombo");
    QVERIFY2(combo, "profileCombo must exist on the home page");
    const QVariant model = combo->property("model");
    QStringList entries = model.toStringList();
    QVERIFY2(!entries.isEmpty(), "profile combo must expose the fixture profiles");
    const int index = entries.indexOf(target);
    QVERIFY2(index >= 0, qPrintable(QStringLiteral("fixture profile %1 missing from %2").arg(target, entries.join(QStringLiteral(",")))));

    // A user pick reaches the core through the combo's activated(int) signal;
    // assigning currentIndex alone only moves the visual selection.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate() && combo->isEnabled(), 20000);
    const bool picked = QMetaObject::invokeMethod(combo, "activated", Qt::DirectConnection,
                                                  Q_ARG(int, index));
    QVERIFY2(picked, "profileCombo must expose activated(int)");
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), target, 20000);

    // The authoritative profile can arrive before the selector's pending
    // request completes. Wait for the same gate a user must wait for.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate() && combo->isEnabled(), 20000);
    QVERIFY(QMetaObject::invokeMethod(combo, "activated", Qt::DirectConnection,
                                     Q_ARG(int, entries.indexOf(original))));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), original, 20000);
}

// PROD1, 2026-11-16 audit: a switch issued while the previous one is still
// settling must keep the newest intent. The core used to leave a re-enabled
// role desired but processless because a stale settlement stopped it; the
// snapshot exposes that as desiredEnabled=true with pid<=0.
void RealCoreMatrixTest::rapidProfileSwitchKeepsNewestIntent()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    UiTest::UiTestFixture<RealCoreClient> fixture(socketPath);
    QVERIFY2(fixture.root, "Main.qml did not load");
    RealCoreClient &core = fixture.core;
    QObject *rootObject = fixture.root;
    QQuickWindow *window = fixture.window;
    QVERIFY(window);
    QTRY_VERIFY_WITH_TIMEOUT(core.profiles().size() >= 3, 20000);

    const QString original = core.activeProfile();
    QString target;
    const QStringList profiles = core.profiles();
    for (const QString &profile : profiles)
        if (profile != original) { target = profile; break; }
    QVERIFY(!target.isEmpty());

    auto *combo = itemByName(rootObject, "profileCombo");
    QVERIFY2(combo, "profileCombo must exist on the home page");
    const QStringList entries = combo->property("model").toStringList();
    const int targetIndex = entries.indexOf(target);
    const int originalIndex = entries.indexOf(original);
    QVERIFY2(targetIndex >= 0 && originalIndex >= 0,
             qPrintable(QStringLiteral("fixture profiles missing from %1").arg(entries.join(QStringLiteral(",")))));

    // Two clicks back to back: do not wait for the first switch to settle.
    QVERIFY(QMetaObject::invokeMethod(combo, "activated", Qt::DirectConnection,
                                      Q_ARG(int, targetIndex)));
    QVERIFY(QMetaObject::invokeMethod(combo, "activated", Qt::DirectConnection,
                                      Q_ARG(int, originalIndex)));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), original, 20000);

    // Every role the newest profile contains must converge to a running
    // process, not remain desired-enabled without one.
    QTRY_VERIFY_WITH_TIMEOUT(([&]() -> bool {
        const int rows = core.roles()->rowCount();
        if (rows == 0) return false;
        for (int row = 0; row < rows; ++row) {
            const RoleSnapshot role = core.roles()->roleAt(row);
            const bool member = core.profilesForRole(role.id).contains(original);
            if (member && !role.desiredEnabled) return false;
            if (!member && role.desiredEnabled) return false;
            if (member && role.pid <= 0 && role.lastError.isEmpty()) return false;
        }
        return true;
    })(), 30000);
}

void RealCoreMatrixTest::incompatibleProfileIsRejectedAndResynced()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    UiTest::UiTestFixture<RealCoreClient> fixture(socketPath);
    QVERIFY2(fixture.root, "Main.qml did not load");
    RealCoreClient &core = fixture.core;
    QVERIFY2(fixture.window, "no window");
    QTRY_VERIFY_WITH_TIMEOUT(core.profiles().size() >= 3, 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() >= 2, 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);

    const QString original = core.activeProfile();
    QString target;
    const QStringList profiles = core.profiles();
    for (const QString &profile : profiles)
        if (profile != original) { target = profile; break; }
    QVERIFY(!target.isEmpty());

    // The fixture gives each non-default profile one role. Make the excluded
    // role the global default route while it is still enabled by the active
    // profile, then switch to the profile that disables it.
    QString excluded;
    for (int row = 0; row < core.roles()->rowCount(); ++row) {
        const RoleSnapshot role = core.roles()->roleAt(row);
        if (!core.profilesForRole(role.id).contains(target)) { excluded = role.id; break; }
    }
    QVERIFY2(!excluded.isEmpty(), "no role is excluded by the target profile");

    // 09G-W4.4 replaced the old fail-closed rejection of this switch with one
    // ATOMIC operation: the target profile's configured default takes ownership
    // through the protected handover, so the effective owner never points at a
    // role the active profile disables. The surviving invariant is the pair:
    // the switch COMMITS, and the committed default route belongs to the new
    // profile (here: direct, because `target` configured no role default).
    QSignalSpy finished(&core, &RealCoreClient::commandFinished);
    QVERIFY(finished.isValid());
    QVERIFY2(waitForCommand(finished, core.connectAll(), &error), qPrintable(error));
    QTRY_VERIFY_WITH_TIMEOUT(core.aggregateState() != QStringLiteral("Stopped"), 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setBypassMode(excluded), &error), qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), excluded, 10000);

    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setActiveProfile(target), &error), qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), target, 20000);
    // No committed state may leave the effective owner outside the active
    // profile (AUD1 §2.5) — that is what the old rejection was protecting.
    const QString committedDefault = core.bypassMode();
    if (committedDefault != QStringLiteral("direct")) {
        QVERIFY2(core.profilesForRole(committedDefault).contains(target),
                 qPrintable(QStringLiteral("active profile %1 does not contain the committed "
                                           "default route %2")
                                .arg(target, committedDefault)));
    }
    QVERIFY2(core.lastCommandError().isEmpty(), qPrintable(core.lastCommandError()));
}

// PROD5 (2026-11-16 audit §7 UI2): every mutation the window exposes must
// have a real-core IPC round-trip. Profile creation, moving a role between
// profiles (including the live active-profile reconcile), import, remove,
// validate and rediscover run against the owned core and its real files.
void RealCoreMatrixTest::mutationMatrixDrivesTheCore()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() >= 2, 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.commandChannelReady(), 20000);

    const auto rowOf = [&](const QString &id) -> int {
        for (int row = 0; row < core.roles()->rowCount(); ++row)
            if (core.roles()->roleAt(row).id == id) return row;
        return -1;
    };
    const int alphaRow = rowOf(QStringLiteral("alpha"));
    const int betaRow = rowOf(QStringLiteral("beta"));
    QVERIFY(alphaRow >= 0 && betaRow >= 0);

    // CreateProfile -> the core writes the profile and the snapshot lists it.
    // 09G-W2.3: the completion is request-scoped (commandFinished).
    QSignalSpy created(&core, &RealCoreClient::commandFinished);
    QVERIFY(created.isValid());
    const QString profile = QStringLiteral("matrix-mutations");
    const QString createRequest = core.createProfile(profile, {QStringLiteral("alpha")});
    QTRY_VERIFY_WITH_TIMEOUT(created.count() >= 1, 20000);
    const QList<QVariant> creation = created.takeFirst();
    QCOMPARE(creation.at(0).toString(), createRequest);
    QCOMPARE(creation.at(1).toString(), QStringLiteral("CreateProfile"));
    QVERIFY2(creation.at(2).toBool(), qPrintable(creation.at(3).toString()));
    QTRY_VERIFY_WITH_TIMEOUT(core.profiles().contains(profile), 20000);

    // Switching to it disables the role it does not contain.
    QSignalSpy finished(&core, &RealCoreClient::commandFinished);
    QVERIFY(finished.isValid());
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setActiveProfile(profile), &error), qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), profile, 20000);
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->roleAt(alphaRow).desiredEnabled, true, 20000);
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->roleAt(betaRow).desiredEnabled, false, 20000);

    // Moving beta into the live profile starts it without a restart.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QSignalSpy moved(&core, &RealCoreClient::commandFinished);
    QVERIFY(moved.isValid());
    const QString moveRequest = core.setTunnelProfiles(
        QStringLiteral("beta"), {QStringLiteral("default"), profile});
    QString moveError;
    bool moveOk = false;
    const bool moveCompleted = QTest::qWaitFor([&] {
        for (const QList<QVariant> &row : moved) {
            if (row.at(0).toString() != moveRequest) continue;
            moveOk = row.at(2).toBool();
            moveError = row.at(3).toString();
            return true;
        }
        return false;
    }, 10000);
    QVERIFY2(moveCompleted, "moving beta did not complete its command");
    QVERIFY2(moveOk, qPrintable(QStringLiteral("moving beta failed: %1").arg(moveError)));
    QTRY_VERIFY_WITH_TIMEOUT(core.profilesForRole(QStringLiteral("beta")).contains(profile), 10000);
    const bool betaEnabled = QTest::qWaitFor([&] {
        return core.roles()->roleAt(betaRow).desiredEnabled;
    }, 20000);
    QVERIFY2(betaEnabled,
             qPrintable(QStringLiteral("moving beta into the active profile did not enable it: lastCommandError=%1 routeAuthorityError=%2 activeProfile=%3 membership=%4")
                            .arg(core.lastCommandError(), core.routeAuthorityError(), core.activeProfile(),
                                 core.profilesForRole(QStringLiteral("beta")).join(QLatin1Char(',')))));

    // Moving it out again disables it; the role stays in default.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setTunnelProfiles(
        QStringLiteral("beta"), {QStringLiteral("default")}), &error), qPrintable(error));
    QTRY_VERIFY_WITH_TIMEOUT(!core.profilesForRole(QStringLiteral("beta")).contains(profile), 10000);
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->roleAt(betaRow).desiredEnabled, false, 20000);

    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setActiveProfile(QStringLiteral("default")), &error),
             qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), QStringLiteral("default"), 20000);
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->roleAt(alphaRow).desiredEnabled, true, 20000);
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->roleAt(betaRow).desiredEnabled, true, 20000);

    // Create -> live role -> RemoveTunnel deletes it (09G-W3.10: the matrix
    // create/remove rows are live and the role is visible immediately).
    // Profile changes may still be closing the mutation gate after the
    // authoritative profile name has arrived.
    QTRY_VERIFY_WITH_TIMEOUT(core.commandChannelReady() && core.safeToMutate(), 20000);
    const QString importedName = QStringLiteral("imported-matrix");
    QSignalSpy imported(&core, &RealCoreClient::commandFinished);
    QVERIFY(imported.isValid());
    const QString importRequest = core.createTunnel(
        {{QStringLiteral("name"), importedName},
         {QStringLiteral("protocol"), QStringLiteral("openconnect")},
         {QStringLiteral("gateway"), QStringLiteral("198.51.100.1")},
         {QStringLiteral("username"), QStringLiteral("tester")},
         {QStringLiteral("password_file"), QDir::tempPath() + QStringLiteral("/oc.password")}});
    QVERIFY(!importRequest.isEmpty());
    const auto importCompleted = [&]() {
        for (const QList<QVariant> &row : imported)
            if (row.at(0).toString() == importRequest &&
                row.at(1).toString() == QStringLiteral("CreateTunnel")) return true;
        return false;
    };
    QTRY_VERIFY_WITH_TIMEOUT(importCompleted(), 20000);
    bool importOk = false;
    for (const QList<QVariant> &row : imported) {
        if (row.at(0).toString() == importRequest
            && row.at(1).toString() == QStringLiteral("CreateTunnel"))
            importOk = row.at(2).toBool();
    }
    QVERIFY2(importOk, qPrintable(core.lastCommandError()));
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowForId(importedName) >= 0, 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.removeTunnel(importedName), &error), qPrintable(error));
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowForId(importedName) < 0, 20000);

    // A Ready role on the current epoch is either validated (empty error) or
    // reports the typed ineligibility; both are real core answers, and either
    // way the role keeps its Ready truth.
    core.validateRole(QStringLiteral("alpha"));
    QTest::qWait(300);
    const QString validateError = core.lastCommandError();
    QVERIFY2(validateError.isEmpty() || validateError.contains(QStringLiteral("not eligible")),
             qPrintable(validateError));
    QVERIFY(!core.roles()->roleAt(alphaRow).state.isEmpty());
    core.rediscoverEndpoints(QStringLiteral("alpha"));
    QTest::qWait(300);
    QCOMPARE(core.lastCommandError(), QString());
    QVERIFY(!core.roles()->roleAt(alphaRow).state.isEmpty());
}

void RealCoreMatrixTest::routingListsRoundTrip()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() >= 1, 20000);

    core.refreshRoutingLists();
    QTRY_VERIFY_WITH_TIMEOUT(!core.routingLists().isEmpty(), 15000);

    // The fixture owns exact alpha/beta lists (roadmap §12.6): the test is
    // hermetic to its own data, not to a developer host naming (P1-UI9).
    const QVariantMap before = core.routingLists();
    QVERIFY2(before.contains(QStringLiteral("alpha")),
             qPrintable(QStringLiteral("fixture lists missing: %1").arg(before.keys().join(QStringLiteral(",")))));
    const QString listName = QStringLiteral("alpha");
    const QString original = before.value(listName).toString();
    const QString marker = QStringLiteral("kikimora-matrix-test.example");
    const QString payload = original + marker + QStringLiteral("\n");

    core.saveRoutingList(listName, payload);
    QTRY_VERIFY_WITH_TIMEOUT(core.lastCommandMessage().contains(QStringLiteral("saved")), 30000);
    QVERIFY2(!core.lastCommandMessage().contains(QStringLiteral("did not restart")),
             qPrintable(core.lastCommandMessage()));

    core.refreshRoutingLists();
    QTRY_VERIFY_WITH_TIMEOUT(
        core.routingLists().value(listName).toString().contains(marker), 15000);

    // Put the operator's list back exactly as it was.
    core.saveRoutingList(listName, original);
    QTRY_VERIFY_WITH_TIMEOUT(core.lastCommandMessage().contains(QStringLiteral("saved")), 30000);
    core.refreshRoutingLists();
    // A save normalises the file (blank lines go, entries are lowered), so compare meaning:
    // the test marker is gone and every comment line survived.
    QTRY_VERIFY_WITH_TIMEOUT(
        !core.routingLists().value(listName).toString().contains(marker), 15000);
    QCOMPARE(core.routingLists().value(listName).toString().count(QLatin1Char('#')),
             original.count(QLatin1Char('#')));
}

// 09G-W3.10: the create is live — the same running core adds the role to
// the composition immediately (stopped, desired=false) and the remove is
// live; no response mentions a restart.
void RealCoreMatrixTest::createTunnelIsLive()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));

    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() >= 1, 20000);

    const QString name = QStringLiteral("matrix-%1").arg(QDateTime::currentMSecsSinceEpoch());
    QSignalSpy created(&core, &RealCoreClient::commandFinished);
    QVERIFY(created.isValid());
    const QString createRequest = core.createTunnel({{QStringLiteral("name"), name},
                       {QStringLiteral("protocol"), QStringLiteral("openconnect")},
                       {QStringLiteral("endpoint"), QStringLiteral("https://vpn.example")},
                       {QStringLiteral("username"), QStringLiteral("lab")},
                       {QStringLiteral("password_file"), QDir::tempPath() + QStringLiteral("/oc.password")},
                       {QStringLiteral("profile"), QStringLiteral("matrix")}});

    QTRY_VERIFY_WITH_TIMEOUT(created.count() >= 1, 15000);
    bool createOk = false;
    QString createMessage;
    for (const QList<QVariant> &row : created) {
        if (row.at(0).toString() == createRequest
            && row.at(1).toString() == QStringLiteral("CreateTunnel")) {
            createOk = row.at(2).toBool();
            createMessage = row.at(3).toString();
        }
    }
    QVERIFY2(createOk, qPrintable(createMessage.isEmpty() ? core.lastCommandError() : createMessage));
    QVERIFY2(!createMessage.contains(QStringLiteral("restart"), Qt::CaseInsensitive),
             qPrintable(createMessage));

    // The role is live in the authoritative snapshot right away: stopped,
    // desired=false, in the requested profile.
    const int liveRow = core.roles()->rowForId(name);
    QVERIFY2(liveRow >= 0, qPrintable(QStringLiteral("the created role is not live: %1")
                                          .arg(core.roles()->rowCount())));
    const RoleSnapshot live = core.roles()->roleAt(liveRow);
    QCOMPARE(live.state, QStringLiteral("Stopped"));
    QCOMPARE(live.desiredEnabled, false);
    QVERIFY(core.profilesForRole(name).contains(QStringLiteral("matrix")));

    // Moving the live role's membership commits immediately.
    QSignalSpy moved(&core, &RealCoreClient::commandFinished);
    QVERIFY(moved.isValid());
    const QString moveRequest = core.setTunnelProfiles(name, {QStringLiteral("matrix-moved")});
    QTRY_VERIFY_WITH_TIMEOUT(moved.count() >= 1, 15000);
    bool moveOk = false;
    for (const QList<QVariant> &row : moved) {
        if (row.at(0).toString() == moveRequest
            && row.at(1).toString() == QStringLiteral("SetTunnelProfiles"))
            moveOk = row.at(2).toBool();
    }
    QVERIFY2(moveOk, qPrintable(core.lastCommandError()));
    QTRY_VERIFY_WITH_TIMEOUT(core.profilesForRole(name).contains(QStringLiteral("matrix-moved")), 15000);

    // The live remove: the role leaves the composition immediately and no
    // response mentions a restart.
    QSignalSpy removed(&core, &RealCoreClient::commandFinished);
    QVERIFY(removed.isValid());
    const QString removeRequest = core.removeTunnel(name);
    QTRY_VERIFY_WITH_TIMEOUT(removed.count() >= 1, 15000);
    bool removeOk = false;
    QString removeMessage;
    for (const QList<QVariant> &row : removed) {
        if (row.at(0).toString() == removeRequest
            && row.at(1).toString() == QStringLiteral("RemoveTunnel")) {
            removeOk = row.at(2).toBool();
            removeMessage = row.at(3).toString();
        }
    }
    QVERIFY2(removeOk, qPrintable(removeMessage.isEmpty() ? core.lastCommandError() : removeMessage));
    QVERIFY2(!removeMessage.contains(QStringLiteral("restart"), Qt::CaseInsensitive),
             qPrintable(removeMessage));
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowForId(name) < 0, 15000);
}

void RealCoreMatrixTest::setRoleIpv6RoundTrip()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));
    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() == 2, 20000);

    // The fixture role starts with the AAAA policy on: flip it off and back
    // through the same command the drawer switch drives.
    const auto ipv6Dump = [&core]() {
        QString states;
        for (int i = 0; i < core.roles()->rowCount(); ++i) {
            const QVariantMap r = core.roles()->get(i);
            states += QStringLiteral("%1 ipv6=%2 route=%3; ")
                          .arg(r.value(QStringLiteral("roleId")).toString())
                          .arg(r.value(QStringLiteral("leshyIpv6")).toBool())
                          .arg(r.value(QStringLiteral("routeReady")).toBool());
        }
        return QStringLiteral("rows=%1 error='%2' %3")
            .arg(core.roles()->rowCount())
            .arg(core.lastCommandError(), states);
    };
    QTRY_COMPARE_WITH_TIMEOUT(core.roles()->rowCount(), 2, 20000);
    QElapsedTimer ipv6Timer;
    ipv6Timer.start();
    while (!core.roles()->roleAt(0).leshyIpv6 && ipv6Timer.elapsed() < 10000)
        QTest::qWait(100);
    if (!core.roles()->roleAt(0).leshyIpv6)
        QFAIL(qPrintable(QStringLiteral("initial leshyIpv6 must be true: %1").arg(ipv6Dump())));
    core.setRoleIpv6(QStringLiteral("alpha"), false);
    ipv6Timer.restart();
    while (core.roles()->roleAt(0).leshyIpv6 && ipv6Timer.elapsed() < 20000)
        QTest::qWait(100);
    if (core.roles()->roleAt(0).leshyIpv6)
        QFAIL(qPrintable(QStringLiteral("SetRoleIpv6(false) did not apply: %1").arg(ipv6Dump())));
    const qulonglong revisionBeforeTrue = core.revision();
    core.setRoleIpv6(QStringLiteral("alpha"), true);
    ipv6Timer.restart();
    while (!core.roles()->roleAt(0).leshyIpv6 && ipv6Timer.elapsed() < 20000)
        QTest::qWait(100);
    if (!core.roles()->roleAt(0).leshyIpv6)
        QFAIL(qPrintable(QStringLiteral("SetRoleIpv6(true) did not apply: %1 rev %2->%3")
                             .arg(ipv6Dump())
                             .arg(revisionBeforeTrue)
                             .arg(core.revision())));
}

void RealCoreMatrixTest::setBypassModeRoundTrip()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));
    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() == 2, 20000);
    // R8B 2.7: the runtime default route requires a desired (connected) role.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    core.connectAll();
    QTRY_VERIFY_WITH_TIMEOUT(core.aggregateState() != QStringLiteral("Stopped"), 20000);

    // Default is direct; a role-backed rule round-trips and comes back.
    // Starting is insufficient for a default owner. Windows adapter creation
    // can finish after the aggregate leaves Stopped.
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() == 2 &&
                             core.roles()->roleAt(0).stateText == QStringLiteral("Ready") &&
                             core.roles()->roleAt(1).stateText == QStringLiteral("Ready"), 45000);
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), QStringLiteral("direct"), 20000);
    core.setBypassMode(QStringLiteral("alpha"));
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), QStringLiteral("alpha"), 20000);
    core.setBypassMode(QStringLiteral("direct"));
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), QStringLiteral("direct"), 20000);
}

// PC8A §1.1 (2026-11-17 post-X1 audit): a membership edit that would leave
// the active profile without its live bypass owner is rejected by the core.
// Rejected membership edits must never appear in the client cache, even while
// the request is in flight; the failure response carries no new snapshot.
void RealCoreMatrixTest::bypassOwnerMembershipRejectionResyncs()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));
    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() == 2, 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.commandChannelReady(), 20000);
    // R8B 2.7: the runtime default route requires a desired (connected) role.
    QSignalSpy finished(&core, &RealCoreClient::commandFinished);
    QVERIFY(finished.isValid());
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.connectAll(), &error), qPrintable(error));
    QTRY_VERIFY_WITH_TIMEOUT(core.aggregateState() != QStringLiteral("Stopped"), 20000);

    // The fixture's home profile contains exactly alpha. Make alpha the
    // global default route while the live profile enables it.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setActiveProfile(QStringLiteral("home")), &error),
             qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.activeProfile(), QStringLiteral("home"), 20000);
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    QVERIFY2(waitForCommand(finished, core.setBypassMode(QStringLiteral("alpha")), &error),
             qPrintable(error));
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), QStringLiteral("alpha"), 20000);

    const QStringList authoritative = core.profilesForRole(QStringLiteral("alpha"));
    QVERIFY(!authoritative.isEmpty());

    // Move alpha out of its live profile. The core must reject it (the
    // catch-all would point at a disabled tunnel), and the request must not
    // change the authoritative cache before the rejection arrives.
    QTRY_VERIFY_WITH_TIMEOUT(core.safeToMutate(), 20000);
    const QString request = core.setTunnelProfiles(
        QStringLiteral("alpha"), QStringList{QStringLiteral("default")});
    QVERIFY(!request.isEmpty());
    QCOMPARE(core.profilesForRole(QStringLiteral("alpha")), authoritative);
    QTRY_VERIFY_WITH_TIMEOUT(core.lastCommandError().contains(QStringLiteral("default route")), 10000);
    QTRY_COMPARE_WITH_TIMEOUT(core.profilesForRole(QStringLiteral("alpha")), authoritative, 10000);
    // The rejected edit changed nothing authoritative: alpha stays desired
    // and the bypass owner is unchanged.
    QTRY_COMPARE_WITH_TIMEOUT(core.bypassMode(), QStringLiteral("alpha"), 10000);
}

void RealCoreMatrixTest::diagnosticsCaptureRoundTrip()
{
    std::unique_ptr<UiTest::LiveCoreFixture> liveCore;
    QString error, socketPath;
    QVERIFY2(startOwnedCore(liveCore, &error, &socketPath), qPrintable(error));
    RealCoreClient core(socketPath, nullptr);
    QTRY_VERIFY_WITH_TIMEOUT(core.roles()->rowCount() == 2, 20000);

    // The core runs with --diagnostics-host-sources=false: the capture works
    // end to end while reading no ambient host logs (the fixture spool lives
    // under <root>/state/diagnostics).
    core.setDiagnosticsCapture(true);
    QTRY_VERIFY_WITH_TIMEOUT(core.diagnostics().contains(QStringLiteral("capture")), 20000);
    QVariantMap capture = core.diagnostics().value(QStringLiteral("capture")).toMap();
    QTRY_COMPARE_WITH_TIMEOUT(capture.value(QStringLiteral("enabled")).toBool(), true, 20000);

    core.setDiagnosticsCapture(false);
    QTRY_VERIFY_WITH_TIMEOUT(
        !core.diagnostics().value(QStringLiteral("capture")).toMap().value(QStringLiteral("enabled")).toBool(),
        20000);
}

int main(int argc, char **argv)
{
    UiTest::ensureProductionBootstrap();
    QApplication app(argc, argv);
    app.setApplicationName(QStringLiteral("Kikimora"));
    app.setOrganizationName(QStringLiteral("Kikimora"));
    RealCoreMatrixTest test;
    return QTest::qExec(&test, argc, argv);
}

#include "RealCoreMatrixTest.moc"
