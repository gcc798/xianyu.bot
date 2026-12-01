package service

import "strings"

// RequiresLiveXianyuData 保守判断问题是否依赖闲鱼当前商品、订单或物流状态。
func RequiresLiveXianyuData(query string) bool {
	for _, phrase := range []string{
		"还有货", "有货吗", "有库存", "库存", "卖掉了吗", "卖出去了吗", "现在能买", "当前价格", "现在多少钱",
		"发货了吗", "发出了吗", "订单到哪", "订单状态", "物流", "快递到哪", "包裹在哪", "签收了吗", "退款进度", "付款了吗",
	} {
		if strings.Contains(query, phrase) {
			return true
		}
	}
	return false
}
