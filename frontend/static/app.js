(function () {
    function createDefaultSession() {
        return {
            roles: [],
            companies: [],
            records: [],
            latestOperation: null,
            sessionStartedAt: new Date().toISOString(),
            theme: 'light',
            hiddenResidentCodes: [],
            hiddenNpcKeys: [],
            suppressedTravelResidentCodes: [],
            historicalNpcs: [],
            visibleNpcCodes: [],
            currentSession: null
        }
    }

    const defaultCloudSyncAdminBaseUrl = 'https://nirvana-notes.cn/nirvana-city-admin'

    function createTransferParty(label) {
        return {label, resident: null, options: [], loading: false, searchID: 0}
    }

    function padDatePart(value) {
        return String(value).padStart(2, '0')
    }

    function localDateText(value) {
        const date = value instanceof Date ? value : new Date(value)
        return `${date.getFullYear()}-${padDatePart(date.getMonth() + 1)}-${padDatePart(date.getDate())}`
    }

    function shanghaiTodayText() {
        const values = {}
        new Intl.DateTimeFormat('en-US', {
            timeZone: 'Asia/Shanghai',
            year: 'numeric',
            month: '2-digit',
            day: '2-digit'
        }).formatToParts(new Date()).forEach(part => {
            if (part.type !== 'literal') values[part.type] = part.value
        })
        return `${values.year}-${values.month}-${values.day}`
    }

    const ledgerDatePickerOptions = {
        disabledDate(date) { return localDateText(date) > shanghaiTodayText() }
    }

    function detectBasePath() {
        const marker = '/static/app.js'
        const scripts = Array.prototype.slice.call(document.scripts || [])
        const current = document.currentScript || scripts.find(script => {
            const source = script && (script.src || script.getAttribute('src') || '')
            return source.includes(marker)
        })
        const source = current && (current.src || current.getAttribute('src'))
        if (!source) return ''
        try {
            const pathname = new URL(source, window.location.href).pathname
            const index = pathname.lastIndexOf(marker)
            if (index <= 0) return ''
            return pathname.slice(0, index).replace(/\/+$/, '')
        } catch (err) {
            return ''
        }
    }

    const basePath = detectBasePath()
    const minuteMs = 60 * 1000
    const internshipLimit = 15
    const reminderInterval = 5
    const reminderStorageKey = 'ncpt-internship-reminders:' + basePath

    // Keep only the latest round per visit and identity change, including across reloads.
    let reminderHistory = {session: null, rounds: {}}
    function readReminderHistory(session) {
        if (reminderHistory.session !== session) reminderHistory = {session, rounds: {}}
        try {
            const saved = JSON.parse(localStorage.getItem(reminderStorageKey))
            if (saved?.session === session && saved?.rounds) {
                for (const [key, round] of Object.entries(saved.rounds)) {
                    if (Number.isInteger(round) && round > (reminderHistory.rounds[key] ?? -1)) {
                        reminderHistory.rounds[key] = round
                    }
                }
            }
        } catch (err) { /* Storage may be unavailable in a private browser. */ }
        return reminderHistory.rounds
    }

    function markReminded(waits) {
        for (const wait of waits) reminderHistory.rounds[wait.key] = wait.round
        try {
            localStorage.setItem(reminderStorageKey, JSON.stringify(reminderHistory))
        } catch (err) { /* In-memory history still prevents duplicates on this page. */ }
    }

    function appPath(path) {
        if (!path || path[0] !== '/') return path
        return basePath + path
    }

    function ensureOfflineDepsReady() {
        const missing = []
        if (!window.Vue) missing.push('Vue')
        if (!window.ELEMENT) missing.push('Element UI')
        if (!missing.length) return true
        const message = `本地依赖加载失败：${missing.join('、')}`
        const app = document.getElementById('app')
        if (app) {
            app.innerHTML = '<div style="padding:16px;border:1px solid #f56c6c;background:#fef0f0;color:#f56c6c;border-radius:6px;line-height:1.7;white-space:pre-line;">' + message + '</div>'
        } else {
            alert(message)
        }
        return false
    }

    if (!ensureOfflineDepsReady()) throw new Error('Offline dependencies missing')

    Vue.component('player-resident-card', {
        props: {
            role: {type: Object, required: true},
            cardStyle: {type: Object, default: () => ({})},
            displayName: {type: String, default: ''},
            leaveTimeLabel: {type: String, default: ''},
            internshipWait: Object,
            salaryPaid: {type: Boolean, default: null},
            showClose: {type: Boolean, default: false},
            outOfCityUpdating: {type: Boolean, default: false}
        },
        template: `
            <div class="resident-card" :class="{'internship-overdue': internshipWait?.overdue}"
                 :style="internshipWait?.overdue ? {'--leave-color': cardStyle.backgroundColor} : cardStyle"
                 @contextmenu.prevent="$emit('summary', role)">
                <div class="resident-title">
                    <strong class="resident-name-edit">
                        <span class="resident-name-text" title="点击编辑资料和备注" @click.stop="$emit('profile', role)">{{ displayName }}</span>
                        <span class="resident-code-text">#{{ role.code }}</span>
                    </strong>
                    <el-button
                        v-if="showClose"
                        class="resident-close-btn"
                        type="text"
                        icon="el-icon-close"
                        @click.stop="$emit('hide', role)"
                    ></el-button>
                </div>
                <div class="resident-meta-line resident-gold-state-line">
                    <span class="meta-link" @click.stop="$emit('gold', role)">💰 {{ role.balance }}</span>
                    <span class="resident-out-of-city-control" @click.stop>
                        <span class="resident-out-of-city-label">出城状态</span>
                        <el-switch
                            :value="Boolean(role.outOfCity)"
                            :disabled="outOfCityUpdating"
                            aria-label="出城状态"
                            title="打开表示已出城，关闭表示在城内"
                            @change="$emit('out-of-city-change', role, $event)"
                        ></el-switch>
                    </span>
                </div>
                <div class="resident-meta-line">
                    <span class="meta-link" @click.stop="$emit('identity', role)">{{ role.identityCurrent || '未设置' }}</span>
                    <span v-if="salaryPaid !== null" class="resident-salary" :class="{paid: salaryPaid}">
                        {{ salaryPaid ? '已发工资' : '未发工资' }}
                    </span>
                </div>
                <div class="resident-meta-line">
                    <span class="meta-link leave-time" @click.stop="$emit('time', role)">{{ leaveTimeLabel }}</span>
                </div>
                <div v-if="internshipWait" class="resident-meta-line internship-wait">
                    已 {{ internshipWait.minutes }} 分钟无归属部门
                </div>
            </div>
        `
    })

    new Vue({
        el: '#app',
        data: {
            session: createDefaultSession(),
            theme: 'light',
            csrfToken: '',
            serverStats: {todayEntered: 0, currentInCity: 0, dailyExpense: 0},
            playersCollapsed: false,
            companiesCollapsed: false,
            npcsCollapsed: false,
            operateVisible: false,
            goldCompanyName: '', goldSubmitting:false, goldRequest:null,
            companyConfigVisible:false, companyForm:{}, companyAccounts:[], companySearchID:0, companySaving:false,
            memberListVisible:false, memberListCompanyId:'',
            companyMemberVisible:false, memberForm:{}, companyCandidates:[],
            companyHistoryVisible:false, companyHistoryRows:[], companyHistorySession:'', historyCompanyName:'',
            transferVisible: false,
            transferSubmitting: false,
            transferParties: [],
            transferAmount: 1,
            transferRequest: null,
            identityVisible: false,
            identityPreview: null,
            identityPreviewRequest: 0,
            identityPreviewError: '',
            identitySubmitting: false,
            timeVisible: false,
            summaryVisible: false,
            addVisible: false,
            npcAddVisible: false,
            npcConfigVisible: false,
            maintenanceVisible: false,
            maintenanceQuery: '',
            maintenanceSearchPerformed: false,
            maintenanceResults: [],
            maintenanceSelectedRole: null,
            ledgerVisible: false,
            ledgerMode: 'city',
            ledgerResident: null,
            ledgerDate: '',
            ledgerRecords: [],
            ledgerPage: 1,
            ledgerPageSize: 20,
            ledgerPageSizes: [20, 50, 100],
            ledgerTotal: 0,
            ledgerLoading: false,
            ledgerError: '',
            ledgerRequestID: 0,
            ledgerDatePickerOptions,
            openCityVisible: false,
            citySubmitting: false,
            openCityOperator: '',
            openCityDate: '',
            openCityTimeMode: '14:30',
            openCityCustomTime: '',
            openCityTimePresets: ['14:30', '18:30'],
            newRoleName: '',
            newRoleIdentity: '',
            newRoleDepartment: '城防部',
            newRoleCustomDepartment: '',
            newRoleBalance: 0,
            newRoleCode: '',
            newRoleEnterTime: '',
            newRoleStayHours: 2,
            stayHourMarks: {'0.5': '0.5', '1': '1', '1.5': '1.5', '2': '2', '2.5': '2.5', '3': '3', '3.5': '3.5', '4': '4', '4.5': '4.5', '5': '5', '5.5': '5.5', '6': '6', '6.5': '6.5', '7': '7'},
            newRoleIdentityHistory: [],
            operateType: 'allocate',
            operateAmount: 1,
            operateRemark: '',
            allocateCategory: '工资',
            allocateCustomReason: '',
            currentRole: null,
            summaryRole: null,
            summary: {},
            newRoleCodeDisable: false,
            newRoleNameDisable: false,
            roleSearchPerformed: false,
            roleMatchedCandidates: [],
            roleSelectedCandidateKey: '',
            playerSearchQuery: '',
            playerSearchVisible: true,
            playerSearchPerformed: false,
            playerSearchResults: [],
            playerProfileVisible: false,
            playerProfileRole: null,
            outOfCityUpdating: {},
            residentProfileVisible: false,
            residentProfileRole: null,
            residentProfileOriginalName: '',
            residentProfileOriginalCode: '',
            residentProfileName: '',
            residentProfileCode: '',
            residentProfileRemark: '',
            npcSearchCode: '',
            npcSearchName: '',
            npcSearchPerformed: false,
            npcMatchedCandidates: [],
            npcAddSearchCode: '',
            npcAddSearchName: '',
            npcAddSearchPerformed: false,
            npcAddMatchedCandidates: [],
            npcAddSelectedCode: '',
            npcNewName: '',
            npcNewCode: '',
            npcNewIdentity: '',
            npcNewBalance: 0,
            nowTimestamp: Date.now(),
            nowTicker: null,
            serverOffset: 0,
            internshipAlerts: [],
            internshipAlertVisible: false,
            identityDepartment: '城防部',
            identityCustomDepartment: '',
            identityStage: '实习中',
            timeAddHours: 0.5,
            operatingDepartments: [],
            enterTimeGroups: [
                {label: '下午场', times: ['14:30', '15:00', '15:30', '16:00', '16:30', '17:00']},
                {label: '晚上场', times: ['18:30', '19:00', '19:30', '20:00', '20:30', '21:00', '21:30', '22:00', '22:30', '23:00', '23:30']}
            ],
            identityStages: ['实习中', '实习完成', '入职考核', '正式员工'],
            matchedHistoricalPlayer: null,
            cloudSyncVisible: false,
            cloudSyncLoading: false,
            cloudSyncAdminBaseUrl: '',
            cloudSyncPassword: '',
            cloudSyncToken: '',
            cloudSyncResult: null,
            cloudSyncError: '',
            cloudAutoSyncLoading: false,
            cloudAutoSyncStatus: {
                enabled: false,
                pending: 0,
                blocked: 0,
                lastSuccessAt: '',
                lastError: '',
                lastErrorAt: '',
                nextRetryAt: ''
            }
        },
        computed: {
            roles() { return this.session.roles || [] },
            records() { return this.session.records || [] },
            players() { return this.roles.filter(r => r.type === 'player') },
            npcs() { return this.roles.filter(r => r.type === 'npc') },
            salaryPaidByCode() {
                const paid = new Map()
                for (const role of this.players) {
                    if (this.parseIdentityText(role.identityCurrent).stage === '正式员工') {
                        paid.set(this.normalizeResidentCode(role.code), false)
                    }
                }
                // The server scopes records to the opening time, including earlier visits in this session.
                for (const record of this.records) {
                    if (record.voided || (record.typeCode !== 'in' && record.typeCode !== 'allocate')) continue
                    if (!record.remark?.includes('工资')) continue
                    const code = this.normalizeResidentCode(record.code)
                    if (paid.has(code)) paid.set(code, true)
                }
                return paid
            },
            unpaidSalaryCount() {
                let count = 0
                for (const paid of this.salaryPaidByCode.values()) {
                    if (!paid) count++
                }
                return count
            },
            internshipWaits() {
                const waits = {}
                for (const role of this.players) {
                    if (!role.travelId || role.outOfCity) continue
                    const latest = role.identityHistoryItems?.[0]
                    if (!latest) continue
                    const current = this.parseIdentityText(role.identityCurrent)
                    if (current.stage !== '实习完成') continue
                    // A deleted or unrelated history entry cannot establish the current start time.
                    const recorded = this.parseIdentityText(latest.identity)
                    if (recorded.department !== current.department || recorded.stage !== current.stage) continue
                    const start = Date.parse(latest.occurredAt)
                    const leave = Date.parse(role.leaveTime)
                    if (!(Date.parse(role.enterTime) <= start && start <= this.nowTimestamp && this.nowTimestamp < leave)) continue
                    const minutes = Math.floor((this.nowTimestamp - start) / minuteMs)
                    waits[role.travelId] = {
                        role, start, leave, minutes,
                        key: `${role.travelId}:${latest.id}:${start}`,
                        overdue: minutes >= internshipLimit,
                        round: Math.floor((minutes - internshipLimit) / reminderInterval)
                    }
                }
                return waits
            },
            sortedPlayers() {
                const getLeaveAt = (player) => {
                    const time = new Date(player.leaveTime).getTime()
                    return Number.isFinite(time) ? time : Number.MAX_SAFE_INTEGER
                }
                return this.players.slice().sort((a, b) => {
                    const leaveDiff = getLeaveAt(a) - getLeaveAt(b)
                    if (leaveDiff !== 0) return leaveDiff
                    return String(a.code || '').trim().localeCompare(String(b.code || '').trim(), 'zh-Hans-CN', {sensitivity: 'base'})
                })
            },
            cityResidentStats() {
                return {
                    todayEntered: this.serverStats.todayEntered || 0,
                    currentInCity: this.serverStats.currentInCity || 0
                }
            },
            groupedNpcs() {
                const groups = new Map()
                const hiddenNpcKeys = new Set(this.session.hiddenNpcKeys || [])
                this.npcs.filter(npc => !hiddenNpcKeys.has(this.npcVisibilityKey(npc))).forEach((npc) => {
                    const rawIdentity = String(npc.identityCurrent || '').trim()
                    const department = this.departments.find(dept => rawIdentity.startsWith(dept)) || '未分组'
                    if (!groups.has(department)) groups.set(department, [])
                    groups.get(department).push(npc)
                })
                return this.departments
                    .filter(dept => groups.has(dept))
                    .map(dept => ({department: dept, members: groups.get(dept)}))
                    .concat(Array.from(groups.keys()).filter(dept => !this.departments.includes(dept)).map(dept => ({department: dept, members: groups.get(dept)})))
            },
            dailyExpense() { return this.serverStats.dailyExpense || 0 },
            transferProblem() {
                const [from, to] = this.transferParties
                if (!from?.resident || !to?.resident) return ''
                if (from.resident.code === to.resident.code) return '支出人和收入人不能相同'
                if (!Number.isSafeInteger(this.transferAmount) || this.transferAmount <= 0) return '请输入正整数数量'
                if (from.resident.balance < this.transferAmount) {
                    return `支出人当前余额 ${from.resident.balance} 根，还差 ${this.transferAmount - from.resident.balance} 根金条`
                }
                return ''
            },
            canTransfer() {
                return this.transferParties.length === 2 && this.transferParties.every(party => party.resident) && !this.transferProblem
            },
            latestOperationTimeText() { return this.session.latestOperation?.time || '暂无' },
            latestOperationContentText() { return this.session.latestOperation?.content || '暂无' },
            companyHistorySessions() { return [...new Set(this.companyHistoryRows.map(m => m.sessionOpenedAt))] },
            memberListCompany() { return this.session.companies.find(c => c.id === this.memberListCompanyId) },
            selectedCompanyTraveler() { return this.companyCandidates.find(p => p.travelId===this.memberForm.travelId) },
            needsImport() { return !this.session.currentSession },
            identityDepartmentOptions() {
                return this.departments.filter(dept => dept !== '自由人')
            },
            departments() { return this.operatingDepartments.concat(['自由人', '其它']) },
            isAllocation() { return this.operateType === 'allocate' || this.operateType === 'operating_allocate' },
            companyGoldTitle() {
                const labels = {operating_income:'运营收入', operating_expense:'运营支出', operating_allocate:'运营拨付'}
                return this.goldCompanyName ? this.goldCompanyName+' · '+labels[this.operateType] : '金条业务办理'
            },
            identityPreviewQuery() {
                if (!this.identityVisible || !this.currentRole || !this.selectedIdentityPreview) return ''
                return new URLSearchParams({code:this.currentRole.code, identity:this.selectedIdentityPreview}).toString()
            },
            hasIdentityPreview() {
                return this.identityPreview && this.identityPreview.code === this.currentRole?.code && this.identityPreview.identity === this.selectedIdentityPreview
            },
            newResidentIdentityPreview() {
                return this.newRoleDepartment ? this.buildIdentity(this.newRoleDepartment, '实习中', this.newRoleCustomDepartment) : ''
            },
            selectedIdentityPreview() {
                return this.identityDepartment ? this.buildIdentity(this.identityDepartment, this.identityStage, this.identityCustomDepartment) : ''
            },
            cloudSyncResultRows() {
                const result = this.cloudSyncResult || {}
                const row = (label, key) => {
                    const stats = result[key] || {}
                    return {
                        label,
                        created: stats.created || 0,
                        updated: stats.updated || 0,
                        unchanged: stats.unchanged || 0
                    }
                }
                return [row('居民档案', 'residents'), row('金条流水', 'goldRecords'), row('进出城记录', 'travelRecords')]
            },
            ledgerDialogTitle() {
                if (this.ledgerMode === 'resident' && this.ledgerResident) {
                    return `居民流水查询 · ${this.displayResidentName(this.ledgerResident.name)} #${this.ledgerResident.code}`
                }
                return '城邦流水查询'
            },
            cloudSyncArchivedText() {
                if (!this.cloudSyncResult) return ''
                return this.cloudSyncResult.archivedPayload ? '已归档' : '未归档'
            },
            cloudAutoSyncStatusType() {
                if (!this.cloudAutoSyncStatus.enabled || this.cloudAutoSyncStatus.blocked > 0) return 'warning'
                if (this.cloudAutoSyncStatus.lastError) return 'error'
                return 'success'
            },
            cloudAutoSyncStatusTitle() {
                const status = this.cloudAutoSyncStatus
                if (!status.enabled) return '自动同步未启用：请在 NCPT 运行环境配置同步地址和密码'
                if (status.blocked > 0) return `自动同步有 ${status.blocked} 笔需要处理，另有 ${status.pending || 0} 笔待发送`
                if (status.pending > 0) return `自动同步正在处理 ${status.pending} 笔待发送变更`
                return '自动同步正常，当前没有待发送变更'
            }
        },
        watch: {identityPreviewQuery: 'loadIdentityPreview'},
        methods: {
            idempotencyKey() {
                return `${Date.now()}-${Math.random().toString(16).slice(2)}`
            },
            async api(path, options = {}) {
                const method = options.method || 'GET'
                const headers = Object.assign({'Accept': 'application/json'}, options.headers || {})
                let body = options.body
                if (body && typeof body !== 'string') {
                    headers['Content-Type'] = 'application/json'
                    body = JSON.stringify(body)
                }
                if (method !== 'GET' && method !== 'HEAD') {
                    headers['X-NCFMS-CSRF'] = this.csrfToken
                    headers['Idempotency-Key'] = options.idempotencyKey || this.idempotencyKey()
                }
                const response = await fetch(appPath(path), {method, headers, body, cache: options.cache})
                const contentType = response.headers.get('content-type') || ''
                const data = contentType.includes('application/json') ? await response.json() : await response.text()
                if (!response.ok) {
                    const message = data && data.error ? data.error : `请求失败：${response.status}`
                    const error = new Error(message)
                    error.status = response.status
                    throw error
                }
                return data
            },
            applyState(data, keepTheme = false) {
                if (!data) return
                if (data.csrfToken) this.csrfToken = data.csrfToken
                if (data.operatingDepartments) this.operatingDepartments = data.operatingDepartments
                if (data.session) {
                    this.session = Object.assign(createDefaultSession(), data.session)
                    if (!keepTheme) this.theme = this.session.theme || this.theme || 'light'
                }
                this.serverStats = data.stats || this.serverStats
                this.refreshSelectedRoles()
                if (data.session) {
                    this._retryInternshipCheck = false
                    const serverTime = Date.parse(data.serverTime)
                    if (Number.isFinite(serverTime)) this.serverOffset = serverTime - Date.now()
                    this.updateInternshipClock(true)
                }
            },
            refreshSelectedRoles() {
                if (this.currentRole) {
                    const next = this.findRoleByCode(this.currentRole.code)
                    if (next) this.currentRole = next
                }
                if (this.playerProfileRole) {
                    const next = this.findRoleByCode(this.playerProfileRole.code)
                    if (next) this.playerProfileRole = next
                }
                if (this.residentProfileRole) {
                    const next = this.findResidentByCode(this.residentProfileRole.code)
                    if (next) this.residentProfileRole = next
                }
                if (this.maintenanceSelectedRole) {
                    const next = this.findRoleByCode(this.maintenanceSelectedRole.code)
                    if (next) this.maintenanceSelectedRole = next
                }
            },
            async refresh(keepTheme = false) {
                const previous = this.session
                const data = await this.api('/api/v1/bootstrap', {cache: 'no-store'})
                // A write completed while the reminder check was in flight.
                if (this.session !== previous || this._isDestroyed) return
                if (!data?.session) throw new Error('未获取到本场居民数据')
                this.applyState(data, keepTheme)
            },
            async checkInternshipState() {
                if (document.hidden || this._checkingInternships) return
                this._checkingInternships = true
                try {
                    await this.refresh(true)
                } catch (err) {
                    // A failed visibility refresh may have missed a new internship.
                    this._retryInternshipCheck = true
                    console.warn('暂时无法核实实习状态，将重试', err)
                } finally {
                    this._checkingInternships = false
                }
            },
            updateInternshipClock(fresh = false) {
                clearTimeout(this.nowTicker)
                this.nowTimestamp = Date.now() + this.serverOffset
                const waits = Object.values(this.internshipWaits)
                // Share one timer with the existing departure clock. Wake at exact minute
                // boundaries even when a resident finished between two 30-second ticks.
                let delay = 30000
                for (const wait of waits) {
                    const nextMinute = wait.start + (wait.minutes + 1) * minuteMs
                    delay = Math.min(delay, nextMinute - this.nowTimestamp, wait.leave - this.nowTimestamp)
                }
                this.nowTicker = setTimeout(this.updateInternshipClock, delay)

                const overdue = waits.filter(wait => wait.overdue)
                const active = new Set(this.internshipAlertVisible ? this.internshipAlerts.map(wait => wait.key) : [])
                if (!document.hidden && (overdue.length || this._retryInternshipCheck)) {
                    const rounds = readReminderHistory(this.session.sessionStartedAt)
                    const due = overdue.filter(wait => wait.round > (rounds[wait.key] ?? -1))
                    if (this._retryInternshipCheck || (due.length && !fresh)) {
                        this.checkInternshipState()
                    } else if (due.length) {
                        markReminded(due)
                        due.forEach(wait => active.add(wait.key))
                    }
                }

                // Keep the last rows during the close animation instead of flashing "0 位居民".
                const rows = overdue.filter(wait => active.has(wait.key))
                this.internshipAlertVisible = rows.length > 0
                if (rows.length) this.internshipAlerts = rows.sort((a, b) => a.start - b.start)
            },
            async write(path, body, options = {}) {
                const data = await this.api(path, Object.assign({}, options, {method: options.method || 'POST', body}))
                this.applyState(data)
                return data
            },
            async searchResidents(params) {
                const query = new URLSearchParams()
                Object.keys(params || {}).forEach((key) => {
                    const value = params[key]
                    if (value !== undefined && value !== null && String(value).trim() !== '') {
                        query.set(key, String(value).trim())
                    }
                })
                const data = await this.api(`/api/v1/residents/search?${query.toString()}`)
                return data.residents || []
            },
            async save() {},
            async load() { await this.refresh() },
            normalizeResidentCode(code) { return String(code || '').trim() },
            getNpcGroupColumns(group) {
                return Math.min(4, Math.max(1, (group?.members || []).length))
            },
            getNpcGroupStyle(group) {
                const columns = this.getNpcGroupColumns(group)
                const cardWidth = 176
                const gap = 8
                return {
                    '--npc-group-columns': String(columns),
                    '--npc-group-width': `${columns * cardWidth + (columns - 1) * gap}px`
                }
            },
            formatStayHoursTooltip(value) {
                const hours = Number(value)
                return Number.isFinite(hours) ? `${Number(hours.toFixed(1))} 小时` : ''
            },
            markOperation() {},
            resetPlayerCardSearch() {
                this.playerSearchPerformed = false
                this.playerSearchResults = []
            },
            searchPlayerCards() {
                const query = String(this.playerSearchQuery || '').trim()
                if (!query) {
                    this.resetPlayerCardSearch()
                    return this.$message.warning('请输入编号或姓名后再搜索')
                }
                const codeQuery = this.normalizeResidentCode(query)
                const nameQuery = query.toLowerCase()
                const matches = []
                for (const player of this.sortedPlayers) {
                    const codeMatched = this.normalizeResidentCode(player.code).includes(codeQuery)
                    const nameMatched = String(player.name || '').trim().toLowerCase().includes(nameQuery)
                    if (codeMatched || nameMatched) matches.push(player)
                    if (matches.length >= 5) break
                }
                this.playerSearchPerformed = true
                this.playerSearchResults = matches
                if (!matches.length) return this.$message.warning('未找到匹配的城邦居民')
                this.$message.success(`找到 ${matches.length} 位城邦居民`)
            },
            selectPlayerSearchResult(role) { this.openPlayerProfile(role) },
            openPlayerProfile(role) {
                if (!role) return
                this.playerProfileRole = this.findRoleByCode(role.code) || role
                this.playerProfileVisible = true
            },
            closePlayerProfile() {
                this.playerProfileVisible = false
                this.playerProfileRole = null
            },
            isOutOfCityUpdating(travelID) {
                return Boolean(this.outOfCityUpdating[String(travelID || '')])
            },
            async setTravelOutOfCity(role, outOfCity) {
                const travelID = Number(role && role.travelId)
                if (!Number.isInteger(travelID) || travelID <= 0) {
                    return this.$message.error('该居民暂无有效进城记录')
                }
                const key = String(travelID)
                if (this.outOfCityUpdating[key]) return
                this.$set(this.outOfCityUpdating, key, true)
                try {
                    await this.write('/api/v1/travel/out-of-city', {travelId: travelID, outOfCity: Boolean(outOfCity)})
                    this.$message.success(outOfCity ? '已标记为出城' : '已标记为回城')
                } catch (err) {
                    this.$message.error(err.message || err)
                } finally {
                    this.$delete(this.outOfCityUpdating, key)
                }
            },
            npcVisibilityKey(role) {
                const code = this.normalizeResidentCode(role && role.code)
                const name = String((role && role.name) || '').trim()
                return code && name ? `${code}\u0000${name}` : ''
            },
            isPlayerHidden(role) {
                const code = this.normalizeResidentCode(role && role.code)
                return Boolean(code && (this.session.hiddenResidentCodes || []).some(hiddenCode => this.normalizeResidentCode(hiddenCode) === code))
            },
            isNpcHidden(role) {
                const key = this.npcVisibilityKey(role)
                return Boolean(key && (this.session.hiddenNpcKeys || []).includes(key))
            },
            isPlaceholderResidentName(name) { return String(name || '').trim() === '%暂未登记姓名%' },
            displayResidentName(name) {
                const normalizedName = String(name || '').trim()
                return this.isPlaceholderResidentName(normalizedName) ? '暂未登记姓名' : (normalizedName || '暂未登记姓名')
            },
            residentCodeExists(collection, code) {
                const normalizedCode = this.normalizeResidentCode(code)
                return Boolean(normalizedCode && (collection || []).some(role => this.normalizeResidentCode(role.code) === normalizedCode))
            },
            ensureSessionVisibilityCollections() {},
            ensureSessionNpcCollections() {},
            triggerImport() { this.$message.info('Excel 导入已移除：SQLite 是唯一业务事实来源。') },
            importHistoryData() { this.triggerImport() },
            toSheetTime(v) {
                if (!v) return ''
                const d = new Date(v)
                if (Number.isNaN(d.getTime())) return ''
                const pad = n => String(n).padStart(2, '0')
                return `${d.getFullYear()}/${d.getMonth() + 1}/${d.getDate()} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
            },
            formatHistoryTime(v) { return this.toSheetTime(v) },
            normalizeHistoryEntry(entry) {
                if (entry && typeof entry === 'object') return entry.display || ''
                return String(entry || '').trim()
            },
            syncPlayerToHistorical() {},
            syncNpcToHistorical() {},
            syncResidentRecordNames() { return 0 },
            resetMaintenanceSearch() {
                this.maintenanceQuery = ''
                this.maintenanceSearchPerformed = false
                this.maintenanceResults = []
            },
            resetMaintenanceDialog() {
                this.resetMaintenanceSearch()
                this.maintenanceSelectedRole = null
            },
            openResidentMaintenance() {
                this.resetMaintenanceSearch()
                this.maintenanceSelectedRole = null
                this.maintenanceVisible = true
            },
            openMaintenanceAddNpc() {
                this.resetNpcAddForm()
                this.npcAddVisible = true
            },
            openCityLedger() {
                this.ledgerMode = 'city'
                this.ledgerResident = null
                this.ledgerDate = shanghaiTodayText()
                this.ledgerRecords = []
                this.ledgerPage = 1
                this.ledgerPageSize = 20
                this.ledgerTotal = 0
                this.ledgerError = ''
                this.ledgerVisible = true
                this.$nextTick(() => this.loadLedger(1))
            },
            openGoldTransfer() {
                this.transferParties = [createTransferParty('支出人'), createTransferParty('收入人')]
                this.transferAmount = 1
                this.transferRequest = null
                this.transferVisible = true
            },
            async searchTransferParty(party, input) {
                const query = input.trim()
                const searchID = ++party.searchID
                party.options = []
                party.loading = Boolean(query)
                if (!query) return
                try {
                    const residents = await this.searchResidents({q: query, limit: 10})
                    if (party.searchID === searchID) party.options = residents
                } catch (err) {
                    if (party.searchID === searchID) this.$message.error(err.message)
                } finally {
                    if (party.searchID === searchID) party.loading = false
                }
            },
            async submitTransfer() {
                if (this.transferSubmitting || !this.canTransfer) return
                const [from, to] = this.transferParties
                const payload = {fromCode: from.resident.code, toCode: to.resident.code, amount: this.transferAmount}
                const signature = JSON.stringify(payload)
                if (this.transferRequest?.signature !== signature) {
                    this.transferRequest = {signature, key: this.idempotencyKey()}
                }
                this.transferSubmitting = true
                try {
                    await this.write('/api/v1/gold/transfers', payload, {idempotencyKey: this.transferRequest.key})
                    this.transferVisible = false
                    this.$message.success('转账成功，已生成取出和存入两笔流水')
                } catch (err) {
                    this.$message.error(err.message)
                } finally {
                    this.transferSubmitting = false
                }
            },
            openMaintenanceLedger() {
                if (!this.maintenanceSelectedRole) return this.$message.warning('请先选择居民')
                this.ledgerMode = 'resident'
                this.ledgerResident = {
                    code: this.normalizeResidentCode(this.maintenanceSelectedRole.code),
                    name: this.maintenanceSelectedRole.name
                }
                this.ledgerDate = ''
                this.ledgerRecords = []
                this.ledgerPage = 1
                this.ledgerPageSize = 20
                this.ledgerTotal = 0
                this.ledgerError = ''
                this.ledgerVisible = true
                this.$nextTick(() => this.loadLedger(1))
            },
            resetLedgerDialog() {
                this.ledgerRequestID += 1
                this.ledgerRecords = []
                this.ledgerTotal = 0
                this.ledgerError = ''
                this.ledgerLoading = false
                this.ledgerResident = null
            },
            async loadLedger(page = 1) {
                if (this.ledgerMode === 'city' && !this.ledgerDate) {
                    return this.$message.warning('请选择查询日期')
                }
                if (this.ledgerMode === 'resident' && !this.ledgerResident?.code) {
                    return this.$message.warning('未找到要查询的居民编号')
                }
                const requestID = ++this.ledgerRequestID
                const query = new URLSearchParams()
                query.set('page', String(page))
                query.set('pageSize', String(this.ledgerPageSize))
                if (this.ledgerMode === 'city') query.set('date', this.ledgerDate)
                if (this.ledgerMode === 'resident') query.set('residentCode', this.ledgerResident.code)
                this.ledgerLoading = true
                this.ledgerError = ''
                try {
                    const data = await this.api(`/api/v1/gold/records/query?${query.toString()}`)
                    if (requestID !== this.ledgerRequestID) return
                    this.ledgerRecords = data.records || []
                    this.ledgerPage = Number(data.page) || page
                    this.ledgerTotal = Number(data.total) || 0
                } catch (err) {
                    if (requestID !== this.ledgerRequestID) return
                    this.ledgerRecords = []
                    this.ledgerTotal = 0
                    this.ledgerError = err.message || String(err)
                    this.$message.error(this.ledgerError)
                } finally {
                    if (requestID === this.ledgerRequestID) this.ledgerLoading = false
                }
            },
            queryCityLedger() { return this.loadLedger(1) },
            handleLedgerPageChange(page) { return this.loadLedger(page) },
            handleLedgerSizeChange(pageSize) {
                this.ledgerPageSize = pageSize
                return this.loadLedger(1)
            },
            residentKindLabel(role) {
                return role && role.type === 'npc' ? '常驻居民' : '城邦居民'
            },
            async searchMaintenanceResidents() {
                const query = String(this.maintenanceQuery || '').trim()
                if (!query) {
                    this.resetMaintenanceSearch()
                    return this.$message.warning('请输入编号或姓名后再搜索')
                }
                try {
                    const matches = await this.searchResidents({q: query, limit: 10})
                    this.maintenanceSearchPerformed = true
                    this.maintenanceResults = matches.map((role, index) => ({...role, _candidateKey: `${role.code}-${index}`}))
                    if (!matches.length) return this.$message.warning('未找到匹配的居民')
                    this.$message.success(`找到 ${matches.length} 位居民`)
                } catch (err) {
                    this.$message.error(err.message || err)
                }
            },
            selectMaintenanceResident(role) {
                if (!role) return
                this.ensureResidentFields(role)
                this.maintenanceSelectedRole = this.currentRole
            },
            openMaintenanceGold() {
                if (!this.maintenanceSelectedRole) return this.$message.warning('请先选择居民')
                this.openGoldManage(this.maintenanceSelectedRole)
            },
            openMaintenanceIdentity() {
                if (!this.maintenanceSelectedRole) return this.$message.warning('请先选择居民')
                this.openIdentityManage(this.maintenanceSelectedRole)
            },
            openMaintenanceProfile() {
                if (!this.maintenanceSelectedRole) return this.$message.warning('请先选择居民')
                this.editResidentProfile(this.maintenanceSelectedRole)
            },
            syncResidentReferences(role, oldCode = '') {
                if (!role) return
                const nextCode = this.normalizeResidentCode(role.code)
                const previousCode = this.normalizeResidentCode(oldCode)
                const matches = (target) => {
                    const code = this.normalizeResidentCode(target && target.code)
                    return Boolean(code && (code === nextCode || (previousCode && code === previousCode)))
                }
                if (matches(this.currentRole)) this.currentRole = role
                if (matches(this.playerProfileRole)) this.playerProfileRole = role
                if (matches(this.residentProfileRole)) this.residentProfileRole = role
                if (matches(this.maintenanceSelectedRole)) this.maintenanceSelectedRole = role
                this.maintenanceResults = this.maintenanceResults.map(item => matches(item) ? Object.assign({}, role, {_candidateKey: item._candidateKey}) : item)
            },
            async refreshMaintenanceSelectedByCode(code, oldCode = '') {
                const normalized = this.normalizeResidentCode(code)
                if (!normalized) return
                if (!this.maintenanceVisible && !this.maintenanceSelectedRole) return
                const matches = await this.searchResidents({code: normalized, limit: 5})
                const next = matches.find(role => this.normalizeResidentCode(role.code) === normalized)
                if (next) this.syncResidentReferences(next, oldCode)
            },
            resetResidentProfileForm() {
                this.residentProfileRole = null
                this.residentProfileOriginalName = ''
                this.residentProfileOriginalCode = ''
                this.residentProfileName = ''
                this.residentProfileCode = ''
                this.residentProfileRemark = ''
            },
            editResidentProfile(role) {
                if (!role || (role.type !== 'player' && role.type !== 'npc')) return
                this.residentProfileRole = role
                this.residentProfileOriginalName = String(role.name || '').trim()
                this.residentProfileOriginalCode = this.normalizeResidentCode(role.code)
                this.residentProfileName = this.residentProfileOriginalName
                this.residentProfileCode = this.residentProfileOriginalCode
                this.residentProfileRemark = String(role.remark || '').trim()
                this.residentProfileVisible = true
            },
            async submitResidentProfile() {
                const role = this.residentProfileRole
                if (!role) return
                const oldCode = this.normalizeResidentCode(role.code)
                const nextCode = this.normalizeResidentCode(this.residentProfileCode)
                const nextName = String(this.residentProfileName || '').trim()
                const nextRemark = String(this.residentProfileRemark || '').trim()
                if (!nextCode) return this.$message.warning('编号不能为空')
                if (!nextName) return this.$message.warning('姓名不能为空')
                if (this.isPlaceholderResidentName(nextName)) return this.$message.warning('请填写真实姓名')
                try {
                    await this.write(`/api/v1/residents/${encodeURIComponent(oldCode)}/profile`, {code: nextCode, name: nextName, remark: nextRemark}, {method: 'PATCH'})
                    const nextRole = this.findRoleByCode(nextCode)
                    if (nextRole) this.syncResidentReferences(nextRole, oldCode)
                    await this.refreshMaintenanceSelectedByCode(nextCode, oldCode)
                    this.residentProfileVisible = false
                    this.$message.success('居民资料已更新')
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            buildIdentity(department, stage, customDepartment = '') {
                if (!department) return ''
                if (department === '自由人') return '自由人'
                if (department === '其它') return String(customDepartment || '').trim()
                if (!stage) return ''
                return `${department}${stage}`
            },
            parseIdentityText(identityText) {
                let raw = String(identityText || '').trim()
                const endedDepartment = this.operatingDepartments.find(dept => raw === dept+'实习结束')
                if (endedDepartment) raw = endedDepartment+'实习完成'
                if (!raw || raw === '未设置') return {department: this.departments[0], stage: this.identityStages[0], customDepartment: ''}
                if (raw === '自由人') return {department: '其它', stage: this.identityStages[0], customDepartment: raw}
                const matchedStage = this.identityStages.find(x => raw.endsWith(x))
                const departmentText = matchedStage ? raw.slice(0, -matchedStage.length).trim() : raw
                const fixedDepartments = this.departments.filter(dept => dept !== '自由人' && dept !== '其它')
                if (matchedStage && fixedDepartments.includes(departmentText)) {
                    return {department: departmentText, stage: matchedStage, customDepartment: ''}
                }
                return {department: '其它', stage: this.identityStages[0], customDepartment: raw}
            },
            async exportCurrentData() {
                const link = document.createElement('a')
                const now = new Date()
                const pad = n => String(n).padStart(2, '0')
                link.href = appPath('/api/v1/export/full.xlsx')
                link.download = `涅槃城账本-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}.xlsx`
                document.body.appendChild(link)
                link.click()
                link.remove()
            },
            formatLocalDateValue(date = new Date()) {
                const pad = n => String(n).padStart(2, '0')
                return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
            },
            getDefaultOpenCityTime() {
                const now = new Date()
                const minutes = now.getHours() * 60 + now.getMinutes()
                return minutes >= 18 * 60 + 30 ? '18:30' : '14:30'
            },
            getSelectedOpenCityTime() {
                return this.openCityTimeMode === 'custom' ? String(this.openCityCustomTime || '').trim() : this.openCityTimeMode
            },
            buildOpenCityOpenedAt() {
                const date = String(this.openCityDate || '').trim()
                const time = this.getSelectedOpenCityTime()
                return `${date} ${time}:00`
            },
            openCity() {
                this.openCityOperator = ''
                this.openCityDate = this.formatLocalDateValue(new Date())
                this.openCityTimeMode = this.getDefaultOpenCityTime()
                this.openCityCustomTime = ''
                this.openCityVisible = true
            },
            submitOpenCity() {
                const operator = String(this.openCityOperator || '').trim()
                if (!operator) return this.$message.warning('操作员不能为空')
                if (!this.openCityDate) return this.$message.warning('请选择开城日期')
                const time = this.getSelectedOpenCityTime()
                if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(time)) return this.$message.warning('请输入有效开城时间')
                return this.changeCitySession({operator, openedAt: this.buildOpenCityOpenedAt()})
            },
            closeCity() {
                if (this.needsImport) return this.$message.warning('当前尚未开城，无需闭城。')
                return this.changeCitySession()
            },
            async changeCitySession(nextSession = null) {
                if (this.citySubmitting) return
                this.citySubmitting = true
                try {
                    const warning = await this.salaryWarning()
                    if (!nextSession && this.needsImport) return this.$message.warning('当前尚未开城，无需闭城。')
                    if (!nextSession || warning) {
                        const question = nextSession ? '仍要结束本场并开下一场吗？' : warning ? '仍要闭城吗？' : '确认闭城吗？'
                        const detail = nextSession ? '' : '闭城会记录关城时间，并清空当前“城邦居民”面板；进出城记录仍会保留在导出账本中。'
                        await this.$confirm(warning + question + detail, nextSession ? '开城' : '闭城', {
                            confirmButtonText: warning ? '确认' : '闭城',
                            cancelButtonText: '取消',
                            type: 'warning',
                            distinguishCancelAndClose: true
                        })
                    }
                    if (nextSession) {
                        await this.write('/api/v1/city/open', nextSession)
                        this.openCityVisible = false
                        this.$message.success('开城完成')
                    } else {
                        await this.write('/api/v1/city/close', {})
                        this.$message.success('闭城完成')
                    }
                } catch (err) {
                    if (err !== 'cancel' && err !== 'close') this.$message.error(err.message || err)
                } finally {
                    this.citySubmitting = false
                }
            },
            async salaryWarning() {
                try {
                    await this.refresh(true)
                } catch {
                    return '暂时无法核实本场发薪状态，'
                }
                const count = this.unpaidSalaryCount
                return count ? `还有 ${count} 位正式员工未查到本场工资流水，` : ''
            },
            openAdd() {
                if (this.needsImport) return this.$message.warning('请先开城，再执行该操作。')
                this.newRoleName = ''
                this.newRoleIdentity = ''
                this.newRoleDepartment = this.departments[0]
                this.newRoleCustomDepartment = ''
                this.newRoleCode = ''
                this.newRoleBalance = 0
                this.newRoleEnterTime = this.getDefaultEnterTime()
                this.newRoleStayHours = 2
                this.newRoleIdentityHistory = []
                this.newRoleCodeDisable = false
                this.newRoleNameDisable = false
                this.roleSearchPerformed = false
                this.roleMatchedCandidates = []
                this.roleSelectedCandidateKey = ''
                this.matchedHistoricalPlayer = null
                this.addVisible = true
            },
            cancelAddRole() {
                this.addVisible = false
                this.newRoleCodeDisable = false
                this.newRoleNameDisable = false
                this.roleSearchPerformed = false
                this.roleMatchedCandidates = []
                this.roleSelectedCandidateKey = ''
                this.newRoleIdentity = ''
                this.newRoleCustomDepartment = ''
                this.newRoleIdentityHistory = []
                this.matchedHistoricalPlayer = null
            },
            resetNpcAddForm() {
                this.npcAddSearchCode = ''
                this.npcAddSearchName = ''
                this.npcAddSearchPerformed = false
                this.npcAddMatchedCandidates = []
                this.npcAddSelectedCode = ''
                this.npcNewName = ''
                this.npcNewCode = ''
                this.npcNewIdentity = ''
                this.npcNewBalance = 0
            },
            resetNpcConfigSearch() {
                this.npcSearchCode = ''
                this.npcSearchName = ''
                this.npcSearchPerformed = false
                this.npcMatchedCandidates = []
            },
            openNpcConfig() {
                this.resetNpcConfigSearch()
                this.npcConfigVisible = true
            },
            openAddNpc() {
                if (this.needsImport) return this.$message.warning('请先开城，再执行该操作。')
                this.resetNpcAddForm()
                this.npcAddVisible = true
            },
            cancelNpcConfig() {
                this.npcConfigVisible = false
                this.resetNpcConfigSearch()
            },
            cancelAddNpc() {
                this.npcAddVisible = false
                this.resetNpcAddForm()
            },
            async searchAddNpc() {
                const codeQuery = this.normalizeResidentCode(this.npcAddSearchCode)
                const nameQuery = String(this.npcAddSearchName || '').trim()
                if (!codeQuery && !nameQuery) return this.$message.warning('请输入编号或姓名后再搜索')
                try {
                    const matches = await this.searchResidents({kind: 'npc', code: codeQuery, name: nameQuery, limit: 5})
                    this.npcAddSearchPerformed = true
                    this.npcAddMatchedCandidates = matches.map((npc, index) => ({...npc, _candidateKey: `${npc.code}-${index}`}))
                    this.npcAddSelectedCode = ''
                    if (!matches.length) {
                        this.npcNewCode = String(this.npcAddSearchCode || '').trim()
                        this.npcNewName = String(this.npcAddSearchName || '').trim()
                        this.npcNewIdentity = ''
                        this.npcNewBalance = 0
                        return this.$message.warning('未找到匹配的常驻居民，可手动新增')
                    }
                    this.selectAddNpcCandidate(this.npcAddMatchedCandidates[0]._candidateKey)
                    this.$message.success(`找到 ${matches.length} 位常驻居民`)
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            selectAddNpcCandidate(candidateKey) {
                const candidate = this.npcAddMatchedCandidates.find(npc => npc._candidateKey === candidateKey)
                if (!candidate) return
                this.npcAddSelectedCode = candidate._candidateKey
                this.npcNewName = candidate.name || ''
                this.npcNewCode = candidate.code || ''
                this.npcNewIdentity = candidate.identityCurrent || ''
                this.npcNewBalance = Number(candidate.balance || 0)
            },
            async addNpcRole() {
                const selectedNpc = this.npcAddMatchedCandidates.find(npc => npc._candidateKey === this.npcAddSelectedCode)
                if (selectedNpc) {
                    const code = this.normalizeResidentCode(selectedNpc.code)
                    if (!code) return this.$message.error('常驻居民编号无效')
                    try {
                        if (this.isNpcInConfig(selectedNpc)) {
                            this.npcAddVisible = false
                            this.resetNpcAddForm()
                            return this.$message.info('该常驻居民已在面板中')
                        }
                        await this.write('/api/v1/npc/panel', {code, visible: true})
                        this.npcAddVisible = false
                        this.resetNpcAddForm()
                        return this.$message.success('常驻居民已添加到面板')
                    } catch (err) {
                        return this.$message.error(err.message || err)
                    }
                }
                const name = String(this.npcNewName || '').trim()
                const code = this.normalizeResidentCode(this.npcNewCode)
                const identity = String(this.npcNewIdentity || '').trim() || '未设置'
                const balance = Number(this.npcNewBalance || 0)
                if (!name || !code) return this.$message.error('请填写姓名和编号')
                if (this.isPlaceholderResidentName(name)) return this.$message.error('请填写真实姓名')
                if (!Number.isFinite(balance)) return this.$message.error('请填写有效金条余额')
                try {
                    await this.write('/api/v1/residents/npc', {name, code, identity, balance, visible: true})
                    this.npcAddVisible = false
                    this.resetNpcAddForm()
                    this.$message.success('常驻居民已添加到面板')
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            async searchNpc() {
                const codeQuery = this.normalizeResidentCode(this.npcSearchCode)
                const nameQuery = String(this.npcSearchName || '').trim()
                if (!codeQuery && !nameQuery) return this.$message.warning('请输入编号或姓名后再搜索')
                try {
                    const matches = await this.searchResidents({kind: 'npc', code: codeQuery, name: nameQuery, limit: 10})
                    this.npcSearchPerformed = true
                    this.npcMatchedCandidates = matches.map((npc, index) => ({...npc, _candidateKey: `${npc.code}-${index}`}))
                    if (!matches.length) return this.$message.warning('未找到匹配的常驻居民')
                    this.$message.success(`找到 ${matches.length} 位常驻居民`)
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            isNpcInConfig(role) {
                const code = this.normalizeResidentCode(role && role.code)
                return Boolean(code && this.npcs.some(npc => this.normalizeResidentCode(npc.code) === code))
            },
            async addNpcToConfig(role) {
                const code = this.normalizeResidentCode(role && role.code)
                if (!code) return
                try {
                    await this.write('/api/v1/npc/panel', {code, visible: true})
                    this.$message.success('已加入常驻显示列表')
                } catch (err) {
                    this.$message.error(err.message || err)
                }
            },
            async removeNpcFromConfig(role) {
                if (!role || !role.code) return
                try {
                    await this.write('/api/v1/npc/panel', {code: role.code, visible: false})
                    this.$message.success('已移出常驻显示列表')
                } catch (err) {
                    this.$message.error(err.message || err)
                }
            },
            getDefaultEnterTime() {
                const times = this.enterTimeGroups.reduce((list, group) => list.concat(group.times), [])
                const now = new Date()
                const currentMinutes = now.getHours() * 60 + now.getMinutes()
                let selected = times[0]
                for (const time of times) {
                    const [hours, minutes] = time.split(':').map(Number)
                    const totalMinutes = hours * 60 + minutes
                    if (totalMinutes <= currentMinutes) selected = time
                    else break
                }
                return selected
            },
            buildTodayEnterTimeIso(timeText) { return String(timeText || this.getDefaultEnterTime()) },
            async addRole() {
                const roleCode = this.normalizeResidentCode(this.newRoleCode)
                const roleName = String(this.newRoleName || '').trim()
                if (!roleCode || !roleName) return this.$message.error('请填写姓名和编号')
                if (!this.matchedHistoricalPlayer && !/^\d{5}$/.test(roleCode)) {
                    return this.$message.error('新增居民编号必须为5位数字，例如 1890 应填写为 01890')
                }
                if (this.isPlaceholderResidentName(roleName)) return this.$message.error('请填写真实姓名')
                if (this.residentCodeExists(this.players, roleCode)) return this.$message.error('该居民已在当前城邦中')
                if (this.newRoleStayHours <= 0) return this.$message.error('进城时长必须大于 0')
                if (!this.newRoleEnterTime) return this.$message.error('请选择进城时间')
                const defaultIdentity = this.matchedHistoricalPlayer ? (this.newRoleIdentity || '未设置') : this.buildIdentity(this.newRoleDepartment, '实习中', this.newRoleCustomDepartment)
                if (!defaultIdentity) return this.$message.error(this.newRoleDepartment === '其它' ? '请输入其它身份' : '请选择部门')
                try {
                    await this.write('/api/v1/residents/player/enter', {
                        code: roleCode,
                        name: roleName,
                        balance: Number(this.newRoleBalance || 0),
                        identity: defaultIdentity,
                        enterTime: this.buildTodayEnterTimeIso(this.newRoleEnterTime),
                        stayHours: Number(this.newRoleStayHours || 0)
                    })
                    this.cancelAddRole()
                    this.$message.success('城邦居民已进城')
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            async searchRole() {
                const searchCode = this.normalizeResidentCode(this.newRoleCode)
                if (!searchCode) return this.$message.warning('请输入编号后再搜索')
                try {
                    const matches = await this.searchResidents({kind: 'player', q: searchCode, limit: 5})
                    this.roleSearchPerformed = true
                    this.roleMatchedCandidates = matches.map((role, index) => ({...role, _candidateKey: `${role.code}-${index}`}))
                    this.roleSelectedCandidateKey = ''
                    if (!matches.length) {
                        this.matchedHistoricalPlayer = null
                        this.newRoleIdentityHistory = []
                        this.newRoleCodeDisable = false
                        this.newRoleNameDisable = false
                        return this.$message.warning(`未找到编号为 ${this.newRoleCode} 的城邦居民，可手动新增`)
                    }
                    this.$message.success(`找到 ${matches.length} 位城邦居民，请选择后填入`)
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            selectRoleCandidate(candidateKey) {
                const role = this.roleMatchedCandidates.find(candidate => candidate._candidateKey === candidateKey)
                if (!role) return
                this.newRoleCodeDisable = true
                this.newRoleNameDisable = !this.isPlaceholderResidentName(role.name)
                this.matchedHistoricalPlayer = role
                this.roleSelectedCandidateKey = role._candidateKey
                this.newRoleCode = role.code
                this.newRoleName = role.name
                this.newRoleIdentity = role.identityCurrent || ''
                this.newRoleBalance = role.balance || 0
                this.newRoleIdentityHistory = (role.identityHistory || []).map(x => this.normalizeHistoryEntry(x)).filter(Boolean)
            },
            async openSummary(r) {
                this.summaryRole = r
                try {
                    this.summary = await this.api(`/api/v1/summary?code=${encodeURIComponent(r.code)}`)
                    this.summaryVisible = true
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            getLeaveTimeLabel(role) {
                if (!role.leaveTime) return '未设置'
                const leave = new Date(role.leaveTime)
                const remainMs = leave.getTime() - this.nowTimestamp
                const overdueText = remainMs <= 0 ? '（已到离城时间）' : '离城'
                return `${leave.toLocaleTimeString([], {hour: '2-digit', minute: '2-digit'})} ${overdueText}`
            },
            isSameLocalDay(value, targetTime) {
                if (!value) return false
                const date = new Date(value)
                const target = new Date(targetTime)
                if (Number.isNaN(date.getTime()) || Number.isNaN(target.getTime())) return false
                return date.getFullYear() === target.getFullYear() && date.getMonth() === target.getMonth() && date.getDate() === target.getDate()
            },
            isLeaveTimeReached(role) {
                if (!role || !role.leaveTime) return false
                return new Date(role.leaveTime).getTime() <= this.nowTimestamp
            },
            async hideResidentCard(role) {
                if (!role || !role.code) return
                const isEarlyPlayer = role.type === 'player' && !this.isLeaveTimeReached(role)
                const extraText = isEarlyPlayer ? '未到离城时间的城邦居民会保留金条流水，但会逻辑取消本次进出城记录。' : '仅隐藏显示，不影响档案与流水。'
                try {
                    await this.$confirm(`确认将 ${role.name} 从当前页面隐藏吗？${extraText}`, '确认关闭', {
                        confirmButtonText: '确认隐藏',
                        cancelButtonText: '取消',
                        type: 'warning',
                        distinguishCancelAndClose: true
                    })
                    if (role.type === 'npc') {
                        await this.write('/api/v1/npc/panel', {code: role.code, visible: false})
                    } else {
                        await this.write('/api/v1/travel/hide', {travelId: role.travelId})
                    }
                    this.$message.success('已隐藏')
                } catch (err) {
                    if (err !== 'cancel' && err !== 'close') this.$message.error(err.message || err)
                }
            },
            getResidentCardStyle(role) {
                if (!role.enterTime || !role.leaveTime) return {}
                const leave = new Date(role.leaveTime).getTime()
                const remainMs = leave - this.nowTimestamp
                const oneHourMs = 60 * 60 * 1000
                const green = {r: 103, g: 194, b: 58}
                const red = {r: 217, g: 22, b: 22}
                const lerpColor = (from, to, p) => ({r: Math.round(from.r + (to.r - from.r) * p), g: Math.round(from.g + (to.g - from.g) * p), b: Math.round(from.b + (to.b - from.b) * p)})
                const progress = Math.min(1, Math.max(0, (oneHourMs - remainMs) / oneHourMs))
                return this.getResidentCardColorStyle(lerpColor(green, red, progress))
            },
            getNpcResidentCardStyle() { return this.getResidentCardColorStyle({r: 96, g: 125, b: 139}) },
            getResidentCardColorStyle(rgb) {
                const brightness = (rgb.r * 299 + rgb.g * 587 + rgb.b * 114) / 1000
                const useLightText = brightness < 165
                return {backgroundColor: `rgb(${rgb.r},${rgb.g},${rgb.b})`, color: useLightText ? '#fffdfa' : '#1f2937', boxShadow: useLightText ? '0 6px 14px rgba(0,0,0,.15)' : '0 6px 14px rgba(31,111,209,.14)'}
            },
            ensureResidentFields(r) {
                this.currentRole = r
                if (!this.currentRole.identityCurrent) this.$set(this.currentRole, 'identityCurrent', '未设置')
                if (!this.currentRole.identityHistory) this.$set(this.currentRole, 'identityHistory', [])
                if (!this.currentRole.identityHistoryItems) this.$set(this.currentRole, 'identityHistoryItems', [])
                if (!this.currentRole.timeIncreaseLogs) this.$set(this.currentRole, 'timeIncreaseLogs', [])
                if (this.currentRole.remark == null) this.$set(this.currentRole, 'remark', '')
            },
            companyHours(minutes) {
                return minutes == null ? '未填写' : Number((minutes / 60).toFixed(2)) + ' 小时'
            },
            openCompanyConfig(c) {
                this.companyAccounts = []
                this.companyForm = c ? {id:c.id, name:c.name, accountName:c.accountName, accountCode:c.accountCode, enabled:c.enabled, department:c.department}
                    : {id:'', name:'', accountCode:'', enabled:true, department:''}
                this.companyConfigVisible = true
            },
            async searchCompanyAccounts(q) {
                const request = ++this.companySearchID
                try {
                    const rows = q.trim() ? await this.searchResidents({kind:'npc', q, limit:30}) : []
                    if (request === this.companySearchID) this.companyAccounts = rows
                } catch (err) { this.$message.error(err.message) }
            },
            async saveCompany() {
                const {id, name, accountCode, enabled, department} = this.companyForm
                if (!name || !accountCode) return this.$message.warning('请填写组织名称并选择组织账户')
                if (this.companySaving) return
                this.companySaving = true
                try {
                    await this.write('/api/v1/companies', {id, name, accountCode, enabled, department})
                    this.companyConfigVisible = false
                } catch (err) { this.$message.error(err.message) }
                finally { this.companySaving = false }
            },
            openMemberList(company) {
                this.memberListCompanyId = company.id
                this.memberListVisible = true
            },
            async openCompanyMember(c, m) {
                try {
                    const candidates = m ? [{travelId:m.travelId, code:m.residentCode, name:m.residentName, enterTime:m.enterAt, stayHours:m.stayMinutes/60}]
                        : await this.api('/api/v1/companies/candidates')
                    this.companyCandidates = m ? candidates : candidates.filter(p => !c.members.some(row => !row.canceled && row.residentCode === p.code))
                    this.memberForm = {companyId:c.id, companyName:c.name, id:m?.id || '', travelId:m?.travelId || null,
                        hours:m?.workMinutes == null ? '' : String(Number((m.workMinutes/60).toFixed(4)))}
                    this.companyMemberVisible = true
                } catch (err) { this.$message.error(err.message) }
            },
            async saveCompanyMember() {
                const {companyId, id, travelId, hours} = this.memberForm
                if (!travelId) return this.$message.warning('请选择本场进城居民')
                const minutes = hours === '' ? null : Math.round(Number(hours) * 60)
                if (minutes !== null && (!Number.isSafeInteger(minutes) || Number(hours) < 0)) return this.$message.warning('请输入有效的非负工时')
                if (this.companySaving) return
                this.companySaving = true
                try {
                    await this.write('/api/v1/companies/members', {companyId, id, travelId, workMinutes:minutes})
                    this.companyMemberVisible = false
                } catch (err) { this.$message.error(err.message) }
                finally { this.companySaving = false }
            },
            async removeCompanyMember(c, m) {
                try {
                    await this.$confirm('撤销 '+m.residentName+' 在 '+c.name+' 的本场登记？', '撤销登记')
                    await this.write('/api/v1/companies/members', {companyId:c.id, id:m.id, travelId:m.travelId, remove:true})
                } catch (err) { if (err !== 'cancel' && err !== 'close') this.$message.error(err.message) }
            },
            async openCompanyHistory(c) {
                try {
                    this.companyHistoryRows = await this.api('/api/v1/companies/history?'+new URLSearchParams({companyId:c.id}))
                    this.companyHistorySession = this.companyHistoryRows[0]?.sessionOpenedAt || ''
                    this.historyCompanyName = c.name
                    this.companyHistoryVisible = true
                } catch (err) { this.$message.error(err.message) }
            },
            openCompanyGold(c, type) {
                this.openGoldManage({name:c.accountName, code:c.accountCode, balance:c.balance, type:'npc'})
                this.goldCompanyName = c.name
                this.operateType = type
            },
            openGoldManage(r) {
                this.goldCompanyName = ''
                this.goldRequest = null
                this.ensureResidentFields(r)
                this.operateType = 'allocate'
                this.operateAmount = 2
                this.operateRemark = ''
                this.allocateCategory = '工资'
                this.allocateCustomReason = ''
                this.operateVisible = true
            },
            openIdentityManage(r) {
                this.identityPreview = null
                this.identityPreviewError = ''
                this.ensureResidentFields(r)
                const parsed = this.parseIdentityText(this.currentRole.identityCurrent)
                this.identityDepartment = parsed.department
                this.identityStage = parsed.stage
                this.identityCustomDepartment = parsed.customDepartment || ''
                this.identityVisible = true
            },
            openTimeManage(r) {
                this.ensureResidentFields(r)
                this.timeAddHours = 0.5
                this.timeVisible = true
            },
            async loadIdentityPreview() {
                const query = this.identityPreviewQuery
                const request = ++this.identityPreviewRequest
                this.identityPreview = null
                this.identityPreviewError = ''
                if (!query) return
                try {
                    const preview = await this.api('/api/v1/identity/preview?'+query)
                    if (request === this.identityPreviewRequest && query === this.identityPreviewQuery) this.identityPreview = preview
                } catch (err) {
                    if (request === this.identityPreviewRequest && query === this.identityPreviewQuery) this.identityPreviewError = err.message
                }
            },
            identityOutcomeText(p, saved = false) {
                if (!p) return ''
                if (p.reason === 'credit') return p.companyName+'（#'+p.accountCode+'）运营收入 +'+p.amount+' 根'
                if (p.reason === 'unbound') return p.department+'缺少启用的收款组织，本次入账 0 根。'+(saved ? '已登记该阶段' : '提交后记为已达成')+'，可手工补记 '+p.stageAmount+' 根。'
                if (p.reason === 'reached') return '此前已达成该部门的这一阶段，本次入账 0 根。'
                if (p.reason === 'unchanged') return '身份未变，本次入账 0 根。'
                return '本次身份变更不产生组织运营收入。'
            },
            canVoidLedgerRecord(record) {
                return !!record.transferId || ['operating_income','operating_expense','operating_allocate'].includes(record.typeCode)
            },
            async submitIdentity() {
                if (this.identitySubmitting || !this.hasIdentityPreview) return
                if (!this.identityDepartment) return this.$message.warning('请选择部门')
                if (this.identityDepartment !== '自由人' && this.identityDepartment !== '其它' && !this.identityStage) return this.$message.warning('请选择状态')
                if (this.identityDepartment === '其它' && !String(this.identityCustomDepartment || '').trim()) return this.$message.warning('请输入其它身份')
                const identityText = this.buildIdentity(this.identityDepartment, this.identityStage, this.identityCustomDepartment)
                const code = this.normalizeResidentCode(this.currentRole && this.currentRole.code)
                this.identitySubmitting = true
                try {
                    const data = await this.write('/api/v1/identity', {code, identity: identityText, preview:this.identityPreview})
                    await this.refreshMaintenanceSelectedByCode(code)
                    this.identityVisible = false
                    this.$message.success('身份已保存。'+this.identityOutcomeText(data.identityResult, true))
                } catch (err) {
                    if (err.status === 409) await this.loadIdentityPreview()
                    this.$message.error(err.message)
                } finally { this.identitySubmitting = false }
            },
            async deleteIdentityHistory(idx) {
                if (!this.currentRole || !Array.isArray(this.currentRole.identityHistoryItems)) return
                const item = this.currentRole.identityHistoryItems[idx]
                if (!item || !item.id) return
                try {
                    await this.$confirm('确认删除这条历史身份记录吗？', '删除确认', {type: 'warning'})
                    await this.write(`/api/v1/identity/history/${item.id}`, {}, {method: 'DELETE'})
                    this.$message.success('历史身份记录已删除')
                } catch (err) {
                    if (err !== 'cancel' && err !== 'close') this.$message.error(err.message || err)
                }
            },
            async submitTimeManage() {
                if (!this.currentRole || !this.currentRole.travelId) return this.$message.warning('该居民暂无进城记录')
                const adjustHours = Number(this.timeAddHours)
                if (!Number.isFinite(adjustHours) || adjustHours === 0) return this.$message.warning('请输入有效的调整时长')
                const absHours = Math.abs(adjustHours)
                const withinHalfHourStep = (absHours * 10) % 5 === 0
                const withinRecommendedRange = absHours >= 0.5 && absHours <= 10
                if (!withinHalfHourStep || !withinRecommendedRange) {
                    const reasons = []
                    if (!withinHalfHourStep) reasons.push('时长需为 0.5 小时的倍数')
                    if (!withinRecommendedRange) reasons.push('建议单次调整范围为 -10 ~ -0.5 或 0.5 ~ 10 小时')
                    try {
                        await this.$confirm(`${reasons.join('，')}。是否确认继续？`, '超出默认范围确认', {confirmButtonText: '继续操作', cancelButtonText: '取消', type: 'warning', distinguishCancelAndClose: true})
                    } catch (err) {
                        return
                    }
                }
                try {
                    await this.write('/api/v1/travel/extensions', {travelId: this.currentRole.travelId, hours: adjustHours})
                    this.timeVisible = false
                    this.$message.success('进城时长已调整')
                } catch (err) {
                    this.$message.error(err.message)
                }
            },
            applyTimeIncrease(addHours) { this.timeAddHours = addHours; this.submitTimeManage() },
            formatDateTime(v) {
                if (!v) return '未设置'
                return new Date(v).toLocaleString()
            },
            openOperate(r) { this.openGoldManage(r) },
            async submitOperate() {
                const type = this.operateType
                const amount = Number(this.operateAmount || 0)
                if (!this.currentRole) return
                const code = this.normalizeResidentCode(this.currentRole.code)
                if (!Number.isSafeInteger(amount) || amount <= 0) return this.$message.warning('请输入有效的正整数数量')
                if (this.goldSubmitting) return
                this.goldSubmitting = true
                try {
                    const payload = {
                        code: this.currentRole.code,
                        type,
                        amount,
                        remark: this.operateRemark,
                        allocateCategory: this.allocateCategory,
                        allocateReason: this.allocateCustomReason
                    }
                    const signature = JSON.stringify(payload)
                    if (this.goldRequest?.signature !== signature) this.goldRequest = {signature, key:this.idempotencyKey()}
                    await this.write('/api/v1/gold/records', payload, {idempotencyKey:this.goldRequest.key})
                    await this.refreshMaintenanceSelectedByCode(code)
                    this.operateVisible = false
                    this.$message.success('金条业务已记录')
                } catch (err) {
                    this.$message.error(err.message)
                } finally { this.goldSubmitting = false }
            },
            async voidRecord(r) {
                try {
                    const message = r.transferId
                        ? `${r.remark}。两笔流水将一起作废，金条从收入人扣回并退还支出人。收入人扣回后可能出现负余额。`
                        : ['allocate', 'operating_allocate'].includes(r.typeCode) ? '作废后撤回这笔拨付的城邦支出统计，账户余额变动为 0 根。确认作废？'
                        : '该操作将作废这条记录，并回退对应金额，是否继续？'
                    await this.$confirm(message, r.transferId ? '确认作废整笔转账' : '确认作废', {confirmButtonText: '确定作废', cancelButtonText: '取消', type: 'warning', distinguishCancelAndClose: true})
                    await this.write(`/api/v1/gold/records/${r.id}/void`, {})
                    if (this.ledgerVisible) await this.loadLedger(this.ledgerPage)
                    this.$message.success(r.transferId ? '两笔转账流水已作废' : '流水已作废')
                } catch (err) {
                    if (err !== 'cancel' && err !== 'close') this.$message.error(err.message || err)
                }
            },
            openCloudSync() {
                try {
                    const savedBaseUrl = window.localStorage && window.localStorage.getItem('ncpt-cloud-admin-base-url')
                    if (!this.cloudSyncAdminBaseUrl && String(savedBaseUrl || '').trim()) this.cloudSyncAdminBaseUrl = savedBaseUrl
                } catch (err) {}
                if (!this.cloudSyncAdminBaseUrl) this.cloudSyncAdminBaseUrl = defaultCloudSyncAdminBaseUrl
                this.cloudSyncPassword = ''
                this.cloudSyncResult = null
                this.cloudSyncError = ''
                this.cloudSyncVisible = true
                this.refreshCloudSyncStatus()
            },
            resetCloudSyncToken() {
                this.cloudSyncToken = ''
                this.cloudSyncPassword = ''
                this.cloudSyncResult = null
                this.cloudSyncError = ''
            },
            async refreshCloudSyncStatus() {
                try {
                    const status = await this.api('/api/v1/cloud/ncpt/status')
                    this.cloudAutoSyncStatus = Object.assign({}, this.cloudAutoSyncStatus, status || {})
                } catch (err) {
                    this.cloudAutoSyncStatus = Object.assign({}, this.cloudAutoSyncStatus, {lastError: err.message || String(err)})
                }
            },
            async retryCloudSync() {
                this.cloudAutoSyncLoading = true
                try {
                    const status = await this.api('/api/v1/cloud/ncpt/retry', {method: 'POST', body: {}})
                    this.cloudAutoSyncStatus = Object.assign({}, this.cloudAutoSyncStatus, status || {})
                    this.$message.success('已要求立即重试自动同步')
                } catch (err) {
                    this.$message.error(err.message || String(err))
                    await this.refreshCloudSyncStatus()
                } finally {
                    this.cloudAutoSyncLoading = false
                }
            },
            async submitCloudSync() {
                const adminBaseUrl = String(this.cloudSyncAdminBaseUrl || '').trim()
                const password = String(this.cloudSyncPassword || '')
                if (!adminBaseUrl) return this.$message.warning('请输入 admin 地址')
                if (!password) return this.$message.warning('请输入上传密码')
                this.cloudSyncLoading = true
                this.cloudSyncError = ''
                this.cloudSyncResult = null
                try {
                    try {
                        if (window.localStorage) window.localStorage.setItem('ncpt-cloud-admin-base-url', adminBaseUrl)
                    } catch (err) {}
                    const result = await this.api('/api/v1/cloud/ncpt/sync', {
                        method: 'POST',
                        body: {adminBaseUrl, password}
                    })
                    this.cloudSyncResult = result || {}
                    this.cloudSyncPassword = ''
                    this.$message.success('云端上传完成')
                    await this.refreshCloudSyncStatus()
                } catch (err) {
                    this.cloudSyncError = err.message || String(err)
                    this.$message.error(this.cloudSyncError)
                } finally {
                    this.cloudSyncLoading = false
                }
            },
            balanceOperateRemarkQuerySearch(queryString, cb) {
                const suggestions = ['每日工资', '任务奖励', '罚没违规物资', '税收', '来自人事的爱']
                cb(suggestions.filter(item => item.includes(queryString)).map(item => ({value: item})))
            },
            findRoleByCode(code) {
                const normalized = this.normalizeResidentCode(code)
                return this.roles.find(role => this.normalizeResidentCode(role.code) === normalized)
            },
            findResidentByCode(code) {
                const normalized = this.normalizeResidentCode(code)
                return this.roles.find(role => this.normalizeResidentCode(role.code) === normalized)
            }
        },
        async mounted() {
            document.addEventListener('visibilitychange', this.checkInternshipState)
            try {
                await this.load()
            } catch (err) {
                this.$message.error(`加载本地 SQLite 数据失败：${err.message || err}`)
                this.nowTicker = setTimeout(this.updateInternshipClock, 30000)
                this._retryInternshipCheck = true
            }
        },
        beforeDestroy() {
            clearTimeout(this.nowTicker)
            document.removeEventListener('visibilitychange', this.checkInternshipState)
        }
    })
})()
