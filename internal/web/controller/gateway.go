package controller

import (
	"strconv"

	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/database/model"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/entity"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/middleware"
	"github.com/chengamki-tech/3x-ui-vpg/v3/internal/web/service"

	"github.com/gin-gonic/gin"
)

type GatewayController struct {
	gatewayService *service.GatewayService
}

func NewGatewayController(g *gin.RouterGroup) *GatewayController {
	a := &GatewayController{gatewayService: service.NewGatewayService()}
	a.initRouter(g)
	return a
}

func (a *GatewayController) initRouter(g *gin.RouterGroup) {
	g.GET("/list", a.list)
	g.GET("/get/:id", a.get)
	g.POST("/add", a.add)
	g.POST("/update/:id", a.update)
	g.POST("/del/:id", a.del)
	g.POST("/setEnable/:id", a.setEnable)
	g.GET("/:id/exits", a.listExits)
	g.POST("/:id/exits/:exitId/swap", a.swapExit)
	g.POST("/:id/exits/:exitId/setEnable", a.setExitEnable)
	g.POST("/:id/exits/:exitId/test", a.testExit)
	g.POST("/:id/exits/:exitId/del", a.delExit)
	g.POST("/:id/sync", a.sync)
	g.GET("/socks5/list", a.listSocks5)
	g.POST("/socks5/add", a.addSocks5)
	g.POST("/socks5/del/:exitId", a.delSocks5)
}

func gatewayID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "get"), err)
		return 0, false
	}
	return id, true
}

func (a *GatewayController) list(c *gin.Context) {
	gateways, err := a.gatewayService.List()
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	jsonObj(c, gateways, nil)
}

func (a *GatewayController) get(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	g, err := a.gatewayService.GetById(id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	jsonObj(c, g, nil)
}

func (a *GatewayController) add(c *gin.Context) {
	g, ok := middleware.BindAndValidate[model.Gateway](c)
	if !ok {
		return
	}
	if err := a.gatewayService.Create(c.Request.Context(), g); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.gateways.toasts.created"), g, nil)
}

func (a *GatewayController) update(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	g, ok := middleware.BindAndValidate[model.Gateway](c)
	if !ok {
		return
	}
	if err := a.gatewayService.Update(c.Request.Context(), id, g); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.gateways.toasts.updated"), g, nil)
}

func (a *GatewayController) del(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	if err := a.gatewayService.Delete(c.Request.Context(), id); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.deleted"), nil)
}

func (a *GatewayController) setEnable(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	var req struct {
		Enable bool `json:"enable" form:"enable"`
	}
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	if err := a.gatewayService.SetEnable(c.Request.Context(), id, req.Enable); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.updated"), nil)
}

func (a *GatewayController) listExits(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	exits, err := a.gatewayService.ListExits(id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	jsonObj(c, exits, nil)
}

func (a *GatewayController) swapExit(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	exit, err := a.gatewayService.SwapExit(c.Request.Context(), id, c.Param("exitId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.gateways.toasts.swapStarted"), exit, nil)
}

func (a *GatewayController) setExitEnable(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	var req struct {
		Enable bool `json:"enable" form:"enable"`
	}
	if err := c.ShouldBind(&req); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	exit, err := a.gatewayService.SetExitEnable(c.Request.Context(), id, c.Param("exitId"), req.Enable)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.gateways.toasts.updated"), exit, nil)
}

func (a *GatewayController) testExit(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	result, err := a.gatewayService.TestExit(c.Request.Context(), id, c.Param("exitId"))
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.testFailed"), err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *GatewayController) delExit(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	if err := a.gatewayService.DeleteExit(c.Request.Context(), id, c.Param("exitId")); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.deleted"), nil)
}

func (a *GatewayController) sync(c *gin.Context) {
	id, ok := gatewayID(c)
	if !ok {
		return
	}
	if _, err := a.gatewayService.SyncGateway(c.Request.Context(), id); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	g, err := a.gatewayService.GetById(id)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	jsonMsgObj(c, I18nWeb(c, "pages.gateways.toasts.synced"), g, nil)
}

func (a *GatewayController) listSocks5(c *gin.Context) {
	exits, err := a.gatewayService.ListSocks5Exits(c.Request.Context())
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.loadFailed"), err)
		return
	}
	jsonObj(c, exits, nil)
}

func (a *GatewayController) addSocks5(c *gin.Context) {
	req, ok := middleware.BindAndValidate[entity.Socks5ImportRequest](c)
	if !ok {
		return
	}
	result, err := a.gatewayService.AddSocks5Exits(c.Request.Context(), *req)
	if err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonObj(c, result, nil)
}

func (a *GatewayController) delSocks5(c *gin.Context) {
	if err := a.gatewayService.DeleteSocks5Exit(c.Request.Context(), c.Param("exitId")); err != nil {
		jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.saveFailed"), err)
		return
	}
	jsonMsg(c, I18nWeb(c, "pages.gateways.toasts.deleted"), nil)
}
