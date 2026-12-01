package main

import (
	"path"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/labstack/echo/v5"
)

// registerForkAdminRoutes registers the fork's admin HTML pages on the
// authenticated admin group.
func (a *App) registerForkAdminRoutes(g *echo.Group) {
	pm := a.auth.Perm
	un := a.unrestrictedOnly // Brand management spans brands.

	g.GET(path.Join(uriAdmin, "/settings/brands"), a.adminPage(pm(un(a.ViewBrands), auth.PermSettingsGet)))
	g.GET(path.Join(uriAdmin, "/settings/brands/new"), a.adminPage(pm(un(a.ViewBrand), auth.PermSettingsManage)))
	g.GET(path.Join(uriAdmin, "/settings/brands/:id"), a.adminPage(pm(un(hasID(a.ViewBrand)), auth.PermSettingsGet)))

	g.GET(path.Join(uriAdmin, "/subscribers/tags"), a.adminPage(pm(a.ViewTags, auth.PermSubscribersGetAll, auth.PermSubscribersGet)))

	// Automations.
	g.GET(path.Join(uriAdmin, "/automations"), a.adminPage(pm(a.ViewAutomations, auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/sequences"), a.adminPage(pm(a.ViewSequences, auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/sequences/:id"), a.adminPage(pm(hasID(a.ViewSequence), auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/sequences/by-campaign/:id"), a.adminPage(pm(hasID(a.SequenceOfCampaign), auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/sequences/:id/report"), a.adminPage(pm(hasID(a.ViewSequenceReport), auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/funnel"), a.adminPage(pm(a.ViewFunnel, auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/funnel-map"), a.adminPage(pm(a.ViewFunnelMap, auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/rules"), a.adminPage(pm(a.ViewRules, auth.PermAutomationsGet)))
	g.GET(path.Join(uriAdmin, "/automations/rules/new"), a.adminPage(pm(a.ViewRule, auth.PermAutomationsManage)))
	g.GET(path.Join(uriAdmin, "/automations/rules/:id"), a.adminPage(pm(hasID(a.ViewRule), auth.PermAutomationsGet)))
}

// registerForkAPIRoutes registers the fork's JSON API on the authenticated
// /api group.
func (a *App) registerForkAPIRoutes(g *echo.Group) {
	pm := a.auth.Perm
	un := a.unrestrictedOnly

	g.GET("/api/brands", pm(un(a.GetBrands), auth.PermSettingsGet))
	g.GET("/api/brands/:id", pm(un(hasID(a.GetBrand)), auth.PermSettingsGet))
	g.POST("/api/brands", pm(un(a.CreateBrand), auth.PermSettingsManage))
	g.PUT("/api/brands/:id", pm(un(hasID(a.UpdateBrand)), auth.PermSettingsManage))
	g.DELETE("/api/brands/:id", pm(un(hasID(a.DeleteBrand)), auth.PermSettingsManage))

	g.GET("/api/lists/:id/move", pm(un(hasID(a.GetListMovePlan)), auth.PermListManageAll))
	g.POST("/api/lists/:id/move", pm(un(hasID(a.MoveList)), auth.PermListManageAll))

	g.GET("/api/users/:id/brands", pm(hasID(a.GetUserBrands), auth.PermUsersGet))
	g.PUT("/api/users/:id/brands", pm(un(hasID(a.UpdateUserBrands)), auth.PermUsersManage))

	g.GET("/api/subscribers/brands", pm(a.GetSubscribersBrands, auth.PermSubscribersGetAll, auth.PermSubscribersGet))

	// Tags use the subscriber permissions.
	g.GET("/api/tags", pm(a.GetTags, auth.PermSubscribersGetAll, auth.PermSubscribersGet))
	g.POST("/api/tags", pm(a.CreateTag, auth.PermSubscribersManage))
	g.PUT("/api/tags/:id", pm(hasID(a.UpdateTag), auth.PermSubscribersManage))
	g.DELETE("/api/tags/:id", pm(hasID(a.DeleteTag), auth.PermSubscribersManage))
	g.POST("/api/tags/:id/merge", pm(hasID(a.MergeTag), auth.PermSubscribersManage))
	g.GET("/api/subscribers/:id/tags", pm(hasID(a.GetSubscriberTags), auth.PermSubscribersGetAll, auth.PermSubscribersGet))
	g.PUT("/api/subscribers/tags", pm(a.ManageSubscriberTags, auth.PermSubscribersManage))
	g.PUT("/api/subscribers/query/tags", pm(a.ManageSubscriberTagsByQuery, auth.PermSubscribersManage))

	g.POST("/api/conditions/preview", pm(a.PreviewCondition, auth.PermSubscribersGetAll, auth.PermSubscribersGet))

	// Sequences: automations permissions, plus list permissions in the
	// handlers.
	get, manage := auth.PermAutomationsGet, auth.PermAutomationsManage
	g.GET("/api/sequences", pm(a.GetSequences, get))
	g.POST("/api/sequences", pm(a.CreateSequence, manage))
	g.GET("/api/sequences/:id", pm(hasID(a.GetSequence), get))
	g.PUT("/api/sequences/:id", pm(hasID(a.UpdateSequence), manage))
	g.DELETE("/api/sequences/:id", pm(hasID(a.DeleteSequence), manage))
	g.PUT("/api/sequences/:id/status", pm(hasID(a.UpdateSequenceStatus), manage))
	g.GET("/api/sequences/:id/problems", pm(hasID(a.GetSequenceProblems), get))
	g.POST("/api/sequences/:id/steps", pm(hasID(a.AddSequenceStep), manage))
	g.PUT("/api/sequences/:id/steps", pm(hasID(a.ReorderSequenceSteps), manage))
	g.PUT("/api/sequences/:id/steps/:step", pm(hasID(a.UpdateSequenceStep), manage))
	g.DELETE("/api/sequences/:id/steps/:step", pm(hasID(a.DeleteSequenceStep), manage))
	g.GET("/api/sequences/:id/report", pm(hasID(a.GetSequenceReport), get))
	g.GET("/api/sequences/:id/enrollments", pm(hasID(a.GetEnrollments), get))
	g.GET("/api/subscribers/:id/automations", pm(hasID(a.GetSubscriberAutomations), get))
	g.GET("/api/subscribers/:id/events", pm(hasID(a.GetSubscriberEvents), get))
	g.GET("/api/funnel", pm(a.GetFunnel, get))
	g.GET("/api/funnel-map", pm(a.GetFunnelMap, get))
	g.POST("/api/sequences/:id/enrollments", pm(hasID(a.EnrollSubscribers), manage))
	g.PUT("/api/sequences/:id/enrollments/:enrollment", pm(hasID(a.UpdateEnrollment), manage))

	// Rules: automations permissions, plus list permissions in the
	// handlers; runs and tests also need a subscribers read permission.
	g.GET("/api/rules", pm(a.GetRules, get))
	g.POST("/api/rules", pm(a.CreateRule, manage))
	g.POST("/api/rules/cycle", pm(a.CheckRuleCycle, manage))
	g.GET("/api/rules/:id", pm(hasID(a.GetRule), get))
	g.PUT("/api/rules/:id", pm(hasID(a.UpdateRule), manage))
	g.DELETE("/api/rules/:id", pm(hasID(a.DeleteRule), manage))
	g.PUT("/api/rules/:id/enabled", pm(hasID(a.UpdateRuleEnabled), manage))
	g.GET("/api/rules/:id/runs", pm(hasID(a.GetRuleRuns), get))
	g.POST("/api/rules/:id/test", pm(hasID(a.TestRule), get))
	g.GET("/api/campaigns/:id/link-actions", pm(hasID(a.GetLinkActions), get))
	g.POST("/api/campaigns/:id/link-actions", pm(hasID(a.CreateLinkAction), manage))

	// Automation alerts are install-wide: users not limited to brands.
	g.GET("/api/automation/alerts", pm(un(a.GetAlerts), get))
	g.DELETE("/api/automation/alerts/:id", pm(un(hasID(a.DismissAlert)), manage))
}
