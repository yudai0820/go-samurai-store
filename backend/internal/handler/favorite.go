package handler

import (
	"database/sql"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/yudai0820/go-samurai-store/backend/internal/database"
)

// --- 1. 型定義（struct） ---

// お気に入り登録リクエストの構造体
type FavoriteRequest struct {
	ProductID int `json:"productId" binding:"required,min=1"`
}

// --- 2. ヘルパー関数 ---

// HTTPリクエストのコンテキストからログインユーザーIDを取得する関数
// 取得に失敗した場合はエラーレスポンスを返し、第2戻り値にfalseを返す
func getUserIDFromContext(c *gin.Context, handlerName string) (int, bool) {
	userClaims, exists := c.Get("user")
	if !exists {
		log.Printf("%s: ユーザー情報がコンテキストにありません", handlerName)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "ログインが必要です"})
		return 0, false
	}
	claims, ok := userClaims.(*JWTCustomClaims) // auth.goファイルで定義した型
	if !ok {
		log.Printf("%s: ユーザー情報の型アサーションに失敗しました", handlerName)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
		return 0, false
	}
	return claims.UserID, true
}

// パスパラメータ（:productId）から商品IDを取得する関数
// 不正な値の場合はエラーレスポンスを返し、第2戻り値にfalseを返す
func getProductIDFromParam(c *gin.Context, handlerName string) (int, bool) {
	productID, err := strconv.Atoi(c.Param("productId"))
	if err != nil || productID < 1 {
		log.Printf("%s: 不正な商品ID形式です: %q", handlerName, c.Param("productId"))
		c.JSON(http.StatusBadRequest, gin.H{"error": "商品IDが不正です"})
		return 0, false
	}
	return productID, true
}

// --- 3. ハンドラ定義 ---

// お気に入り商品一覧を取得する関数（GET /api/favorites）
func ListFavoritesHandler(c *gin.Context) {
	userID, ok := getUserIDFromContext(c, "ListFavoritesHandler")
	if !ok {
		return
	}

	// favoritesテーブルとproductsテーブルを結合し、ログインユーザーのお気に入り商品を取得する
	// 商品一覧APIと同じ形式で返すため、reviewsテーブルも結合して平均評価とレビュー数を集計する
	// 新しくお気に入り登録した商品から順に並べる
	db := database.GetDB()
	query := `
		SELECT
			p.id,
			p.name,
			p.price,
			p.stock,
			p.image_url,
			p.updated_at,
			COALESCE(ROUND(AVG(r.score), 1), 0.0) AS review_avg,
			COUNT(r.id) AS review_count
		FROM favorites AS f
		JOIN products AS p ON f.product_id = p.id
		LEFT JOIN reviews AS r ON p.id = r.product_id
		WHERE f.user_id = ?
		GROUP BY f.id, f.created_at, p.id, p.name, p.price, p.stock, p.image_url, p.updated_at
		ORDER BY f.created_at DESC, f.id DESC
	`
	rows, err := db.Query(query, userID)
	if err != nil {
		log.Printf("お気に入り一覧の取得エラー (UserID=%d): %v", userID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
		return
	}
	defer rows.Close()

	// お気に入りが0件でもnullではなく空配列[]を返すため、空スライスで初期化する
	products := []ProductListItem{} // product.goファイルで定義した型
	for rows.Next() {
		var p ProductListItem
		// image_urlカラムがNULLの場合に対応するため、sql.NullString型で受け取る
		var imageUrl sql.NullString
		if err := rows.Scan(
			&p.ID,
			&p.Name,
			&p.Price,
			&p.Stock,
			&imageUrl,
			&p.UpdatedAt,
			&p.ReviewAvg,
			&p.ReviewCount,
		); err != nil {
			log.Printf("お気に入り商品データのスキャンエラー (UserID=%d): %v", userID, err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
			return
		}
		if imageUrl.Valid {
			p.ImageURL = &imageUrl.String
		}
		products = append(products, p)
	}
	if err := rows.Err(); err != nil {
		log.Printf("お気に入り一覧データ取得中の行エラー (UserID=%d): %v", userID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
		return
	}

	c.JSON(http.StatusOK, products)
}

// 商品をお気に入りに追加する関数（POST /api/favorites）
func AddFavoriteHandler(c *gin.Context) {
	userID, ok := getUserIDFromContext(c, "AddFavoriteHandler")
	if !ok {
		return
	}

	// HTTPリクエストボディをFavoriteRequest構造体にバインドする
	var req FavoriteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		log.Printf("お気に入り登録リクエストのバインドエラー: %v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "商品IDが不正です"})
		return
	}

	db := database.GetDB()

	// 存在しない商品IDの場合は外部キー制約エラーになるため、事前に確認して404を返す
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM products WHERE id = ?)", req.ProductID).Scan(&exists); err != nil {
		log.Printf("商品の存在確認エラー (ProductID=%d): %v", req.ProductID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
		return
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{"error": "商品が見つかりません"})
		return
	}

	// favoritesテーブルには(user_id, product_id)のUNIQUE制約があるため、
	// INSERT IGNOREを使い、登録済みの場合はエラーにせず何もしない（冪等にする）
	query := `
		INSERT IGNORE INTO favorites (user_id, product_id)
		VALUES (?, ?)
	`
	if _, err := db.Exec(query, userID, req.ProductID); err != nil {
		log.Printf("お気に入り登録エラー (UserID=%d, ProductID=%d): %v", userID, req.ProductID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "お気に入りの登録に失敗しました"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "お気に入りに追加しました"})
}

// 特定の商品がお気に入りに登録済みかどうかを確認する関数（GET /api/favorites/:productId）
func GetFavoriteStatusHandler(c *gin.Context) {
	userID, ok := getUserIDFromContext(c, "GetFavoriteStatusHandler")
	if !ok {
		return
	}
	productID, ok := getProductIDFromParam(c, "GetFavoriteStatusHandler")
	if !ok {
		return
	}

	// EXISTSを使うと、該当データの有無を0/1で取得できる
	db := database.GetDB()
	var isFavorite bool
	query := `SELECT EXISTS(SELECT 1 FROM favorites WHERE user_id = ? AND product_id = ?)`
	if err := db.QueryRow(query, userID, productID).Scan(&isFavorite); err != nil {
		log.Printf("お気に入り状態の取得エラー (UserID=%d, ProductID=%d): %v", userID, productID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "サーバーエラーが発生しました"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"isFavorite": isFavorite})
}

// 商品をお気に入りから削除する関数（DELETE /api/favorites/:productId）
func RemoveFavoriteHandler(c *gin.Context) {
	userID, ok := getUserIDFromContext(c, "RemoveFavoriteHandler")
	if !ok {
		return
	}
	productID, ok := getProductIDFromParam(c, "RemoveFavoriteHandler")
	if !ok {
		return
	}

	// 未登録の商品を削除しようとした場合も、結果として「お気に入りでない」状態になるため成功扱いにする
	db := database.GetDB()
	query := `DELETE FROM favorites WHERE user_id = ? AND product_id = ?`
	if _, err := db.Exec(query, userID, productID); err != nil {
		log.Printf("お気に入り削除エラー (UserID=%d, ProductID=%d): %v", userID, productID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "お気に入りの削除に失敗しました"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "お気に入りから削除しました"})
}
